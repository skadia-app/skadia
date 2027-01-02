"""Speech recognition for dictation. Errors are fixed codes and never repeat the input."""

from dataclasses import asdict

from fastapi import APIRouter, Request
from fastapi.responses import JSONResponse
from pydantic import BaseModel
from starlette.requests import ClientDisconnect

from models.speech_process import LANGUAGES, MAX_BYTES, MODELS, SpeechError, speech

router = APIRouter(prefix="/speech")
STATUS = {"busy": 503, "loading": 503, "failed": 503, "too_slow": 504}


class SpeechState(BaseModel):
    model: str | None = None
    state: str  # off, missing, loading, ready or failed
    reason: str | None = None
    present: int = 0
    size: int = 0
    runs_on: dict[str, str] | None = None
    installed: dict[str, int]


class SpeechText(BaseModel):
    text: str
    samples: int
    speech: bool
    incomplete: bool


def _error(code: str, status: int = 400) -> JSONResponse:
    return JSONResponse({"error": code}, status_code=status)


async def _state(model: str) -> SpeechState:
    state = await speech.state(model) if model else {"state": "off"}
    return SpeechState(**state, installed=await speech.installed())


@router.get("/state", response_model=SpeechState)
async def speech_state(model: str = "") -> SpeechState | JSONResponse:
    """State of a model. Never starts a download."""
    if model and model not in MODELS:
        return _error("unknown_model")
    return await _state(model)


@router.put("/model", response_model=SpeechState)
async def choose_model(model: str = "") -> SpeechState | JSONResponse:
    """Provide the chosen model. Without one, stop the download."""
    if model and model not in MODELS:
        return _error("unknown_model")
    await speech.select(model or None)
    return await _state(model)


@router.post("/recognize", response_model=SpeechText)
async def recognize(
    request: Request, model: str = "", language: str = "", final: str = ""
) -> SpeechText | JSONResponse:
    """Recognize 16 kHz mono PCM with 16 bits. Without audio, only start the model."""
    if model not in MODELS:
        return _error("unknown_model")
    if (language and language not in LANGUAGES) or final not in {"", "0", "1"}:
        return _error("invalid")
    audio = bytearray()
    try:
        async for chunk in request.stream():
            audio += chunk
            if len(audio) > MAX_BYTES:
                return _error("too_large", 413)
    except ClientDisconnect:
        return _error("invalid")  # Nobody reads it.
    if len(audio) % 2:
        return _error("invalid")
    try:
        result = await speech.transcribe(
            model, bytes(audio), language or None, final == "1", abandoned=request.is_disconnected
        )
    except SpeechError as exc:
        return _error(str(exc), STATUS[str(exc)])
    return SpeechText(**asdict(result))
