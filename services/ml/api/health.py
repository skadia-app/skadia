"""Health and model status endpoints."""

import os
import platform

from fastapi import APIRouter

router = APIRouter(prefix="/ml", tags=["health"])


@router.get("/models")
async def list_models():
    """Aggregate model status: LLM availability and runtime information."""
    try:
        from config import get_llm_role_statuses

        llm_roles = await get_llm_role_statuses()
    except Exception:
        llm_roles = {}

    return {
        "llm": {"roles": llm_roles},
        "python": platform.python_version(),
        "mode": os.getenv("ML_MODE", "local"),
    }
