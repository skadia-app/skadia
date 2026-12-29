"""Text embedding endpoint for semantic photo search."""

import logging

from fastapi import APIRouter, HTTPException
from pydantic import BaseModel

router = APIRouter()


class TextEmbedRequest(BaseModel):
    text: str


class TextEmbedResponse(BaseModel):
    embedding: list[float]
    dim: int


@router.post("/embed/text", response_model=TextEmbedResponse)
async def embed_text_endpoint(req: TextEmbedRequest) -> TextEmbedResponse:
    """Return a normalized search vector when the text model is ready."""
    if not req.text.strip():
        raise HTTPException(status_code=400, detail="text must not be empty")
    try:
        from models.clip import embed_text

        vec = await embed_text(req.text)
    except Exception as exc:
        logging.getLogger(__name__).warning("Text embedding unavailable: %s", exc)
        raise HTTPException(status_code=503, detail="embedding not ready") from exc
    return TextEmbedResponse(embedding=vec, dim=len(vec))
