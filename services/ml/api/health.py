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


def _detect_gpu() -> dict:
    try:
        import torch

        if torch.cuda.is_available():
            backend = "rocm" if getattr(torch.version, "hip", None) else "cuda"
            return {"type": backend, "name": torch.cuda.get_device_name(0)}
    except ImportError:
        # PyTorch is optional in lightweight setups; fall through to /dev/kfd check.
        pass
    if os.path.exists("/dev/kfd"):
        return {"type": "cpu", "name": "GPU device present, but no active ML backend detected"}
    return {"type": "cpu", "name": "No GPU detected"}
