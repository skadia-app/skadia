import asyncio
import logging
import os
from contextlib import asynccontextmanager

import nats
from fastapi import FastAPI, Header, HTTPException
from fastapi.responses import JSONResponse
from pythonjsonlogger.json import JsonFormatter

from api.embed import router as embed_router
from api.features import router as features_router
from api.health import router as health_router
from api.speech import router as speech_router
from config import (
    ML_CALLBACK_SECRET,
    get_llm_broker_readiness,
    get_local_shadowfs_readiness,
    get_storage_readiness_async,
    storage_readiness_degraded,
)
from db import close_pool, get_pool, is_superuser
from models.clip import text_status
from models.image_process import image_model
from models.model_files import image_files, text_files
from models.speech_process import MODELS, speech
from nats_consumer import start_consumers
from nats_runtime import get_metrics

log_level = os.getenv("LOG_LEVEL", "INFO").upper()

_log_handler = logging.StreamHandler()
_log_handler.setFormatter(
    JsonFormatter(
        fmt="%(asctime)s %(levelname)s %(name)s %(message)s",
        rename_fields={"asctime": "timestamp", "levelname": "level", "name": "logger"},
    )
)
logging.basicConfig(level=getattr(logging, log_level, logging.INFO), handlers=[_log_handler], force=True)
logger = logging.getLogger(__name__)

_nc: nats.NATS | None = None
_consumer_tasks: list = []
_database_superuser = False


@asynccontextmanager
async def lifespan(app: FastAPI):
    global _nc, _consumer_tasks, _database_superuser

    # Startup
    logger.info("ML service starting up")
    try:
        # Initialize database pool
        await get_pool()
        logger.info("Database pool initialized")
        _database_superuser = await is_superuser()
        if _database_superuser:
            logger.warning(
                "The service works as a superuser of the database, with more rights than it needs. "
                "With Compose, stop the services and run ./scripts/setup.sh --database-logins own. "
                "Elsewhere set DATABASE_URL to the address in ML_DATABASE_URL of the database setup."
            )

        # Connect to NATS with resilience callbacks
        nats_url = os.environ.get("NATS_URL", "nats://nats:4222")

        async def _on_disconnect():
            logger.warning("NATS disconnected")

        async def _on_reconnect():
            logger.info("NATS reconnected")

        async def _on_error(e):
            logger.error("NATS error: %s", e)

        _nc = await nats.connect(
            nats_url,
            error_cb=_on_error,
            disconnected_cb=_on_disconnect,
            reconnected_cb=_on_reconnect,
            max_reconnect_attempts=-1,
            reconnect_time_wait=2,
        )
        logger.info("Connected to NATS at %s", nats_url)

        # Check installed text files now instead of during the first search, and
        # continue an interrupted download. Without the directory, wait until a
        # photo or a search needs the model. Unlike Path.is_dir(), this never
        # raises, so an unreadable directory cannot stop the service.
        if os.path.isdir(text_files.directory):
            text_files.request()

        # Start JetStream pull consumers (returns asyncio.Task list)
        _consumer_tasks = await start_consumers(_nc)

        yield
    finally:
        # Shutdown — always clean up consumers, NATS, and DB pools (including
        # asyncpg >= 0.32 min_size background maintainers) even if startup fails.
        logger.info("ML service shutting down")

        tasks, _consumer_tasks = _consumer_tasks, []
        for task in tasks:
            task.cancel()
        if tasks:
            await asyncio.gather(*tasks, return_exceptions=True)

        await asyncio.gather(
            image_model.close(), image_files.close(), text_files.close(), speech.close(), speech.close_files()
        )

        nc, _nc = _nc, None
        if nc and not nc.is_closed:
            await nc.close()

        await close_pool()
        logger.info("ML service shut down complete")


app = FastAPI(title="Skadia ML Service", lifespan=lifespan)


# Probe endpoints are registered FIRST — before any include_router() call below.
# FastAPI resolves routes in registration order; keeping probes first ensures no
# sub-router can ever shadow /livez, /readyz or /health even if someone later
# drops the prefix from api/health.py (which currently uses prefix="/ml").


@app.get("/livez")
async def livez():
    """Liveness probe: process is alive. Does NOT check dependencies."""
    return {"status": "ok"}


@app.get("/health")
async def health():
    """Alias for /livez — backwards compat for ml_probe.go capabilities check."""
    return {"status": "ok"}


@app.get("/readyz")
async def readyz():
    """Readiness probe: returns 200 when dependencies for configured work are ready."""
    issues = {}

    # Check DB
    try:
        pool = await get_pool()
        if pool is not None:
            async with pool.acquire() as conn:
                await conn.execute("SELECT 1")
        else:
            issues["db"] = "not configured"
    except Exception:
        logger.warning("Readiness DB check failed", exc_info=True)
        issues["db"] = "unavailable"

    # Check NATS (only if configured)
    try:
        if _nc is not None:
            if not _nc.is_connected:
                issues["nats"] = "disconnected"
        # If _nc is None, NATS isn't configured — skip check
    except Exception:
        logger.warning("Readiness NATS check failed", exc_info=True)
        issues["nats"] = "unavailable"

    try:
        llm_broker = await get_llm_broker_readiness()
        if llm_broker.get("status") == "degraded":
            issues["llm_broker"] = llm_broker
    except Exception:
        logger.warning("Readiness LLM broker check failed", exc_info=True)
        llm_broker = {"status": "unavailable", "error": "readiness_check_failed"}
        issues["llm_broker"] = llm_broker

    shadowfs = get_local_shadowfs_readiness()
    if shadowfs.get("status") == "degraded":
        issues["shadowfs"] = shadowfs
    storage_read = await get_storage_readiness_async()
    if storage_readiness_degraded(storage_read):
        issues["storage_read"] = storage_read

    if issues:
        return JSONResponse(status_code=503, content={"status": "not ready", **issues, "storage_read": storage_read})
    return {"status": "ready", "llm_broker": llm_broker, "shadowfs": shadowfs, "storage_read": storage_read}


@app.get("/metrics")
async def metrics():
    return get_metrics()


def require_internal_status_token(token: str | None) -> None:
    if not ML_CALLBACK_SECRET:
        raise HTTPException(status_code=503, detail="status token not configured")
    if token != ML_CALLBACK_SECRET:
        raise HTTPException(status_code=401, detail="unauthorized")


@app.get("/status")
async def status(
    x_ml_callback_secret: str | None = Header(default=None, alias="X-ML-Callback-Secret"),
    speech_model: str | None = None,
):
    require_internal_status_token(x_ml_callback_secret)
    try:
        llm_broker = await get_llm_broker_readiness()
    except Exception:
        logger.warning("Status LLM broker readiness check failed", exc_info=True)
        llm_broker = {"status": "unavailable", "roles": {}, "error": "readiness_check_failed"}
    return {
        "service": "ml",
        "git_commit": os.getenv("SKADIA_GIT_COMMIT", "unknown") or "unknown",
        "commit_time": os.getenv("SKADIA_GIT_COMMIT_TIME", "unknown") or "unknown",
        "build_time": os.getenv("SKADIA_BUILD_TIME", "unknown") or "unknown",
        "image_digest": os.getenv("SKADIA_IMAGE_DIGEST", ""),
        "config_version": os.getenv("SKADIA_CONFIG_VERSION", "1") or "1",
        "metrics": get_metrics(),
        "database_superuser": _database_superuser,
        "image_model": image_model.status(),
        "text_model": text_status(),
        # Only the API knows which model the installation uses.
        "speech_model": await speech.state(speech_model) if speech_model in MODELS else None,
        "llm_broker": llm_broker,
    }


app.include_router(features_router)
app.include_router(health_router)
app.include_router(embed_router)
app.include_router(speech_router)

# Defensive: verify no imported router shadowed our probe endpoints.
# Runs at import time — caught immediately if a probe path is accidentally removed
# or if a future sub-router registers a conflicting path before the probes.
_probe_paths = {"/livez", "/readyz", "/health"}
_registered_paths = {route.path for route in app.routes if hasattr(route, "path")}
for _path in _probe_paths:
    assert _path in _registered_paths, f"Probe endpoint {_path!r} missing from app routes — registration order broken"
