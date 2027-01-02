"""Dictation: cuts, filler words, and the real process with a stand-in for the library."""

import asyncio
import errno
import hashlib
import io
import logging
import signal
import sys
import wave
from types import SimpleNamespace

import httpx
import numpy as np
import pytest

import main
import nats_consumer
from api import speech as speech_api
from models import model_files, model_process, speech_model, speech_process
from models.model_files import ModelFiles
from models.speech_cut import EDGE, FORCED, FORCED_FROM, KEEP, RATE, Segment, choose_cut, halves, spoken_part
from models.speech_process import SpeechError, SpeechProcess, Transcript
from models.speech_text import remove_fillers
from tests.test_clip import tiny_model

# ── Cuts ──


def sound(*seconds):
    """Alternate silence and speech, starting with silence."""
    pcm, speech, position = [], [], 0
    for i, length in enumerate(seconds):
        samples = int(length * RATE)
        pcm.append(np.full(samples, 0.5 if i % 2 else 0, np.float32))
        if i % 2:
            speech.append(Segment(position, position + samples))
        position += samples
    return np.concatenate(pcm), speech


@pytest.mark.parametrize(
    ("seconds", "low", "high"),
    [
        ((0, 4, 0.5), 0, 0),  # Still speaking, or a pause inside the sentence.
        ((0, 4, 0.6), 4, 4.6),
        ((0, 2, 0.8), 0, 0),  # Too little speech for a short pause.
        ((0, 0.4, 1.2), 0.4, 1.6),  # A single word.
        ((0, 4, 0.7, 2), 4, 4.7),  # The word that goes on stays open.
        ((0, 2, 0.5, 2, 0.7), 4.5, 5.2),
        ((0, 1, 5, 1), 1, 6),
        ((9, 1), 8.5, 8.5),  # Silence never waits for the first word.
    ],
)
def test_cut_lies_in_a_pause(seconds, low, high):
    pcm, speech = sound(*seconds)
    cut = choose_cut(pcm, speech, final=False)
    assert low * RATE <= cut <= high * RATE
    assert not any(start < cut < end for start, end in speech)
    assert choose_cut(pcm, speech, final=True) == len(pcm)


def test_silence_is_finished_except_for_its_end():
    assert choose_cut(np.zeros(8 * RATE), [], final=False) == 8 * RATE - KEEP
    assert choose_cut(np.zeros(RATE // 4), [], final=False) == 0


def test_speech_without_a_pause_is_cut_at_its_quietest_place():
    pcm, speech = sound(0, 31)
    pcm[24 * RATE : 24 * RATE + RATE // 2] = 0.1
    assert 24 * RATE < choose_cut(pcm, speech, final=False) < 24.5 * RATE
    pcm, speech = sound(0, 29.9)
    assert choose_cut(pcm, speech, final=False) == 0
    assert len(pcm) < FORCED


def test_short_silence_before_speech_does_not_replace_the_forced_cut():
    pcm, speech = sound(0.55, 39.45)
    assert FORCED_FROM <= choose_cut(pcm, speech, final=False) <= FORCED


def test_every_full_request_makes_progress():
    rng = np.random.default_rng(3)
    for _ in range(200):
        pcm, speech = sound(*rng.choice([0.1, 0.3, 0.7, 1.5, 6, 20], 30))
        pcm = pcm[: 40 * RATE]
        speech = [Segment(start, min(end, len(pcm))) for start, end in speech if start < len(pcm)]
        if len(pcm) < FORCED:
            continue
        cut = choose_cut(pcm, speech, final=False)
        assert 0 < cut <= len(pcm)
        # Either a pause was found, or so much is cut that less than a full request remains.
        pause = any(end < cut for _, end in speech)
        assert pause or len(pcm) - cut < FORCED
        inside = any(start < cut < end for start, end in speech)
        assert not inside or FORCED_FROM <= cut <= FORCED


def test_only_speech_with_short_edges_is_recognized():
    pcm, speech = sound(5, 1, 0.3, 1, 10, 1, 5)
    part = spoken_part(pcm, speech, len(pcm))
    # Close segments stay one piece, the long silences are gone.
    assert len(part) == int(3.3 * RATE) + 4 * EDGE
    assert np.count_nonzero(part) == 3 * RATE
    assert len(spoken_part(pcm, speech, 4 * RATE)) == 0


def test_halves_meet_at_a_quiet_place():
    pcm, _ = sound(0, 10)
    pcm[6 * RATE : 6 * RATE + RATE // 2] = 0
    first, second = halves(pcm)
    assert 6 * RATE < len(first) < 6.5 * RATE
    assert np.array_equal(np.concatenate([first, second]), pcm)
    assert halves(pcm[: 4 * RATE - 1]) == []


# ── Filler words ──


@pytest.mark.parametrize(
    ("language", "text", "expected"),
    [
        ("de", "Äh, ich komme.", "Ich komme."),
        ("de", "Das ist, ähm, gut.", "Das ist gut."),
        ("de", "Wir fahren äh morgen ÄHM los.", "Wir fahren morgen los."),
        ("de", "Ich komme. Ähm. Bis dann.", "Ich komme. Bis dann."),
        ("de", "Ich komme, äh.", "Ich komme."),
        ("de", "Ich komme, äh", "Ich komme"),
        ("de", "Äh, ähm, öh, ja.", "Ja."),
        ("de", "Ähm... Also gut.", "Also gut."),
        ("de", "Äh?", "Äh?"),
        ("de", "Ähm.", ""),
        ("de", "Es geht um 800 hm und die Sahne.", "Es geht um 800 hm und die Sahne."),
        ("de", "Ähnlich wie Rahm, sehr fähig.", "Ähnlich wie Rahm, sehr fähig."),
        ("en", "Um, we ride, uh, tomorrow.", "We ride tomorrow."),
        ("en", "An umbrella and an uh-oh.", "An umbrella and an uh-oh."),
        ("en", "Uh huh, the UM campus.", "Uh huh, the UM campus."),
        ("de", "Ich glaube, äh, dass er kommt.", "Ich glaube, dass er kommt."),
        ("de", "Ähm; gut. Äh – ich komme.", "Gut. Ich komme."),
        ("de", "Kommst du (äh) mit?", "Kommst du mit?"),
        ("es", "Está bien, eh.", "Está bien, eh."),
        ("fr", "Euh, je viens demain.", "Je viens demain."),
        ("it", "Ehm, arrivo domani.", "Arrivo domani."),
        ("es", "Eh, llego mañana, ¿eh?", "Llego mañana, ¿eh?"),
        ("", "Um acht, äh, kommt euh Anna. Eh ben.", "Um acht kommt Anna. Eh ben."),
        ("", "", ""),
    ],
)
def test_fillers_go_with_their_comma(language, text, expected):
    assert remove_fillers(text, language) == expected


# ── Process ──

# Only replace the library and the card. Pipe, cuts, fallback, process death
# and replacement are the real ones, without a model or a card in CI.
LIBRARY = r"""
import importlib.machinery, os, runpy, signal, sys, time, types
script, action, *arguments = sys.argv[1:]
sys.path.append(os.path.dirname(os.path.dirname(script)))
from models import isolated
import numpy as np
card = bool(arguments[3:] and arguments[3])
if card and action == 'start':
    os.kill(os.getpid(), signal.SIGSTOP)
def select(device):
    if action == 'access':
        raise PermissionError('secret')
    return 'pci', 'Test Card'
isolated.select_card, isolated.check_opened_card = select, lambda device: None
device = types.SimpleNamespace(kind='vulkan', device_id='pci')
runs = 0
class Model:
    def __init__(self, path, backend, device=None):
        self.device, self.name = device, os.path.basename(path)
    def vad_session(self, n_threads):
        def run(pcm):
            loud = np.flatnonzero(np.diff(np.concatenate(([0], pcm != 0, [0]))))
            return types.SimpleNamespace(segments=[
                types.SimpleNamespace(start_sample=a, end_sample=b) for a, b in loud.reshape(-1, 2).tolist()
            ])
        return types.SimpleNamespace(run=run)
    def session(self, n_threads):
        return self
    def run(self, pcm, language):
        global runs
        runs += 1
        if card and runs == 1 and action == 'check ends early':
            error = Truncated()
            error.partial_result = types.SimpleNamespace(text='And so,')
            raise error
        if card and runs == 1:
            return types.SimpleNamespace(text='Something else.' if action == 'wrong' else CHECK)
        if card and action == 'check ends early':
            return types.SimpleNamespace(text=CHECK if runs == 2 else '')
        if card and action == 'crash':
            os.kill(os.getpid(), signal.SIGKILL)
        if card and action == 'memory':
            raise RuntimeError('out of device memory near secret words')
        if (card and action == 'hang') or action == 'slow':
            os.kill(os.getpid(), signal.SIGSTOP)
        if action == 'broken':
            raise RuntimeError('secret words')
        whole = len(pcm) > 64000
        if action in {'late', 'slow half'}:
            now, passed = time.monotonic(), 7 if action == 'late' else 5 if whole else 9
            time.monotonic = lambda: now + passed
        if action in {'truncated', 'late'} or (action in {'long', 'slow half'} and whole):
            error = Truncated()
            error.partial_result = types.SimpleNamespace(text='secret beginning')
            raise error
        where = 'card' if card else 'cpu'
        return types.SimpleNamespace(text=f'{self.name} {where} {language} {len(pcm) / 16000:.1f}')
CHECK = 'And so, my fellow Americans, ask not what your country can do for you, ask what you can do for your country!'
class Truncated(Exception):
    pass
class Finder:
    # The real library starts every driver it finds while it is imported.
    def find_spec(self, name, path=None, target=None):
        if name == 'transcribe_cpp':
            if not card and os.environ.get('VK_DRIVER_FILES') != '/dev/null':
                os.kill(os.getpid(), signal.SIGKILL)
            return importlib.machinery.ModuleSpec(name, self)
    def create_module(self, spec):
        module = types.ModuleType(spec.name)
        module.Model, module.backends, module.OutputTruncated = Model, lambda: [device], Truncated
        module.set_log_callback = lambda handler: None
        return module
    def exec_module(self, module):
        pass
sys.meta_path.insert(0, Finder())
sys.argv = [script, *arguments]
runpy.run_path(script, run_name='__main__')
"""


def files(directory, name, data=None):
    data = data or name.encode()
    (directory / name).write_bytes(data)
    return ModelFiles(
        directory, {name: (len(data), hashlib.sha256(data).hexdigest())}, "http://127.0.0.1:1", automatic=False
    )


@pytest.fixture
async def dictation(tmp_path, monkeypatch):
    create = asyncio.create_subprocess_exec
    driver = SimpleNamespace(action="ok", now=1000.0, starts=[])

    async def launch(python, isolated, no_cache, script, *arguments, **kwargs):
        driver.starts.append("card" if arguments[-1] else "cpu")
        return await create(python, isolated, no_cache, "-c", LIBRARY, script, driver.action, *arguments, **kwargs)

    monkeypatch.setattr(model_process, "monotonic", lambda: driver.now)
    monkeypatch.setattr(asyncio, "create_subprocess_exec", launch)
    models = {name: files(tmp_path, name) for name in ("nano", "large")}
    audio = io.BytesIO()
    with wave.open(audio, "wb") as recorded:
        recorded.setparams((1, 2, RATE, 0, "NONE", ""))
        recorded.writeframes(recording(0, 5))
    check = files(tmp_path, "check.wav", audio.getvalue())
    speech = SpeechProcess(models, files(tmp_path, "vad"), check, "/dev/dri/renderD128")
    for name in models:
        await ready(speech, name)
    await asyncio.wait_for(check.ready.wait(), 5)
    try:
        yield speech, driver
    finally:
        await speech.close()
        await speech.close_files()


async def ready(speech, model):
    async with asyncio.timeout(5):
        while (await speech.state(model))["state"] != "ready":
            await asyncio.sleep(0.01)


async def present():
    return False


def recording(*seconds):
    return (sound(*seconds)[0] * 32767).astype("<i2").tobytes()


WORD = recording(0.5, 1, 1.5)


async def test_finished_speech_comes_back_as_text(dictation):
    speech, driver = dictation
    assert await speech.transcribe("nano", b"", "de", False, present) == Transcript("", 0, False)
    assert speech.status() == {"state": "gpu", "name": "Test Card"}
    answer = await speech.transcribe("nano", WORD, "de", False, present)
    assert answer == Transcript("nano card de 1.5", int(2.5 * RATE), True)
    assert await speech.transcribe("nano", recording(3), None, False, present) == Transcript("", int(2.5 * RATE), False)
    answer = await speech.transcribe("nano", recording(0, 2), None, True, present)
    assert answer == Transcript("nano card None 2.0", 2 * RATE, True)
    assert driver.starts == ["card"]


async def test_speech_that_ends_the_model_early_is_recognized_in_halves(dictation):
    speech, driver = dictation
    driver.action = "long"
    pcm = recording(0, 5)
    answer = await speech.transcribe("nano", pcm, "de", True, present)
    words = answer.text.split()
    assert words[:3] == words[4:7] == ["nano", "card", "de"]
    assert float(words[3]) + float(words[7]) == pytest.approx(5, abs=0.11)
    assert (answer.samples, answer.incomplete) == (5 * RATE, False)
    assert driver.starts == ["card"]


TWICE = "secret beginning secret beginning"


@pytest.mark.parametrize(
    ("device", "action", "length", "text"),
    [
        ("card", "truncated", 2, "secret beginning"),
        ("card", "truncated", 5, TWICE),
        ("card", "late", 5, "secret beginning"),  # No time for the halves.
        ("", "late", 5, TWICE),  # The CPU may take longer.
        ("card", "slow half", 5, "nano card de"),  # No time for the other half.
    ],
)
async def test_missing_words_are_reported(dictation, device, action, length, text):
    speech, driver = dictation
    speech.device, driver.action = device, action
    answer = await speech.transcribe("nano", recording(0, length), "de", True, present)
    assert (answer.samples, answer.speech, answer.incomplete) == (length * RATE, True, True)
    assert answer.text.rstrip(" .0123456789") == text
    assert driver.starts == ["card" if device else "cpu"]


async def test_the_check_of_the_card_gets_no_second_try(dictation):
    speech, driver = dictation
    driver.action = "check ends early"
    assert " cpu " in (await speech.transcribe("nano", WORD, "de", False, present)).text
    assert (await speech.state("nano"))["runs_on"] == {"state": "cpu", "reason": "check"}


@pytest.mark.parametrize(
    ("action", "reason"),
    [("access", "access"), ("start", "slow"), ("crash", "crash"), ("hang", "slow"), ("memory", "memory")],
)
async def test_the_same_audio_comes_from_the_cpu_when_the_card_fails(dictation, monkeypatch, action, reason):
    speech, driver = dictation
    driver.action = action
    with monkeypatch.context() as limits:
        # A busy test machine must not run into a limit the case is not about.
        if action in {"start", "hang"}:
            limits.setattr(speech_process, "CARD_START_SECONDS" if action == "start" else "CARD_SECONDS", 1)
        answer = await speech.transcribe("nano", WORD, "de", False, present)
    assert answer == Transcript("nano cpu de 1.5", int(2.5 * RATE), True)
    assert (await speech.state("nano"))["runs_on"] == {"state": "cpu", "reason": reason}
    driver.action = "ok"
    driver.now += 899
    assert " cpu " in (await speech.transcribe("nano", WORD, "de", False, present)).text
    assert driver.starts == ["card", "cpu"]
    driver.now += 1
    assert " card " in (await speech.transcribe("nano", WORD, "de", False, present)).text


async def test_wrong_words_rule_out_the_card_for_this_model_only(dictation):
    speech, driver = dictation
    driver.action = "wrong"
    assert " cpu " in (await speech.transcribe("nano", WORD, "de", False, present)).text
    driver.action = "ok"
    driver.now += 1e6
    assert " cpu " in (await speech.transcribe("nano", WORD, "de", False, present)).text
    assert "large card" in (await speech.transcribe("large", WORD, "de", False, present)).text
    assert (await speech.state("nano"))["runs_on"] == {"state": "cpu", "reason": "check"}
    assert (await speech.state("large"))["runs_on"] == {"state": "gpu", "name": "Test Card"}
    assert " cpu " in (await speech.transcribe("nano", WORD, "de", False, present)).text
    assert driver.starts == ["card", "cpu", "card", "cpu"]


async def test_a_card_without_the_recording_is_not_used(dictation, tmp_path, monkeypatch):
    speech, driver = dictation
    asked = []

    async def install(self):
        asked.append(self)
        raise httpx.ConnectError("offline")

    monkeypatch.setattr(ModelFiles, "_install", install)
    monkeypatch.setattr(model_files, "POLL_SECONDS", 0.01)
    audio = (tmp_path / "check.wav").read_bytes()
    (tmp_path / "check.wav").unlink()
    speech.recording.ready.clear()
    assert " cpu " in (await speech.transcribe("nano", WORD, "de", False, present)).text
    assert (await speech.state("nano"))["runs_on"] == {"state": "cpu", "reason": "recording"}
    async with asyncio.timeout(5):
        while not asked:
            await asyncio.sleep(0.01)
    assert asked == [speech.recording]
    (tmp_path / "check.wav").write_bytes(audio)
    async with asyncio.timeout(5):
        while (await speech.state("nano"))["runs_on"].get("reason") == "recording":
            await asyncio.sleep(0.01)
    assert " card " in (await speech.transcribe("nano", WORD, "de", False, present)).text
    assert driver.starts == ["cpu", "card"]


async def test_model_changes_after_the_running_request(dictation):
    speech, _ = dictation
    first, second = await asyncio.gather(
        speech.transcribe("nano", WORD, "de", False, present), speech.transcribe("large", WORD, "fr", False, present)
    )
    assert (first.text, second.text) == ("nano card de 1.5", "large card fr 1.5")


async def test_waiting_ends_with_busy_and_skips_callers_that_left(dictation, monkeypatch):
    speech, driver = dictation
    monkeypatch.setattr(speech_process, "WAIT_SECONDS", 0.05)
    async with speech._turn():
        with pytest.raises(SpeechError, match="busy"):
            await speech.transcribe("nano", WORD, "de", False, present)

    async def left():
        return True

    with pytest.raises(SpeechError):
        await speech.transcribe("nano", WORD, "de", False, left)
    assert driver.starts == []
    assert (await speech.transcribe("nano", WORD, "de", False, present)).speech


async def test_slow_cpu_is_reported_and_stays_usable(dictation, monkeypatch):
    speech, driver = dictation
    speech.device = ""
    driver.action = "slow"
    monkeypatch.setattr(speech_process, "REQUEST_SECONDS", 1)
    for _ in range(4):
        with pytest.raises(SpeechError, match="too_slow"):
            await speech.transcribe("nano", WORD, "de", False, present)
        assert speech.process is None
    driver.action = "ok"
    monkeypatch.setattr(speech_process, "REQUEST_SECONDS", 20)
    assert " cpu " in (await speech.transcribe("nano", WORD, "de", False, present)).text


async def test_slow_start_on_the_cpu_is_no_failure(dictation, monkeypatch):
    speech, driver = dictation
    speech.device = ""
    monkeypatch.setattr(speech_process, "REQUEST_SECONDS", 0.01)
    for _ in range(2):
        with pytest.raises(SpeechError, match="too_slow"):
            await speech.transcribe("nano", WORD, "de", False, present)
        assert (await speech.state("nano"))["state"] == "ready"


async def test_repeated_failures_pause_and_recover_without_a_restart(dictation):
    speech, driver = dictation
    speech.device = ""
    driver.action = "broken"
    for _ in range(3):
        assert (await speech.state("nano"))["state"] == "ready"
        with pytest.raises(SpeechError, match="failed"):
            await speech.transcribe("nano", WORD, "de", False, present)
    state = await speech.state("nano")
    assert (state["state"], state["reason"]) == ("failed", "runtime")
    starts = len(driver.starts)
    with pytest.raises(SpeechError, match="failed"):
        await speech.transcribe("nano", WORD, "de", False, present)
    assert len(driver.starts) == starts
    driver.action = "ok"
    driver.now += 60
    assert (await speech.state("nano"))["state"] == "ready"
    assert (await speech.transcribe("nano", WORD, "de", False, present)).speech


async def test_no_new_photo_starts_while_dictation_uses_the_card(dictation, monkeypatch):
    speech, driver = dictation
    asked = []

    async def before_fetch():
        asked.append(True)
        return True

    model = SimpleNamespace(files=SimpleNamespace(ready=asyncio.Event()), before_fetch=before_fetch)
    model.files.ready.set()
    monkeypatch.setattr(nats_consumer, "speech", speech)
    monkeypatch.setattr(nats_consumer, "image_model", model)
    ready_during_request = []
    ask = speech._ask

    async def observed(*args, **kwargs):
        ready_during_request.append(await nats_consumer._photo_ready(None))
        return await ask(*args, **kwargs)

    monkeypatch.setattr(speech, "_ask", observed)
    await speech.transcribe("nano", WORD, "de", False, present)
    assert ready_during_request == [False, False]  # The card check and the recording.
    assert await nats_consumer._photo_ready(None) and asked == [True]
    speech.device = ""
    await speech.transcribe("nano", WORD, "de", False, present)
    assert ready_during_request[2:] == [True]


async def test_service_stop_ends_a_recognition(dictation):
    speech, driver = dictation
    speech.device = ""
    driver.action = "slow"
    task = asyncio.create_task(speech.transcribe("nano", WORD, "de", False, present))
    async with asyncio.timeout(10):
        while speech.process is None or speech._starting:
            await asyncio.sleep(0.01)
    process = speech.process
    task.cancel()
    with pytest.raises(asyncio.CancelledError):
        await asyncio.wait_for(task, 5)
    assert process.returncode == -signal.SIGKILL


async def test_a_stuck_process_of_either_model_blocks_the_card_for_both(tmp_path, dictation, monkeypatch):
    from models.image_process import ImageProcess

    speech, driver = dictation
    monkeypatch.setattr(model_process, "STOP_SECONDS", 0.01)
    (tmp_path / "image").mkdir()
    image = ImageProcess(tiny_model(tmp_path / "image"), speech.device, speech._blockers)
    stuck = SimpleNamespace(kill=lambda: None, wait=asyncio.Event().wait, returncode=None)
    for owner in (image, speech):
        owner.process = stuck
        await owner.close()
        assert not image._card_available() and not speech._card_available()
        stuck.returncode = -signal.SIGKILL
        assert image._card_available() and speech._card_available()
        stuck.returncode = None
    # One each: neither model is given up.
    assert image._retry_at == speech._retry_at == 0
    speech.process = SimpleNamespace(kill=lambda: None, wait=asyncio.Event().wait, returncode=None)
    await speech.close()
    assert [(await speech.state(name))["state"] for name in speech.models] == ["failed", "failed"]
    stuck.returncode = -signal.SIGKILL
    await image.files.close()


# ── Files ──


async def test_removed_file_is_missing_and_not_downloaded(tmp_path, dictation, monkeypatch):
    speech, _ = dictation
    asked = []

    async def install(self):
        asked.append(self)

    monkeypatch.setattr(ModelFiles, "_install", install)
    (tmp_path / "nano").unlink()
    with pytest.raises(SpeechError, match="loading"):
        await speech.transcribe("nano", WORD, "de", False, present)
    async with asyncio.timeout(5):
        while (await speech.state("nano"))["state"] != "missing":
            await asyncio.sleep(0.01)
    (tmp_path / "large").unlink()
    assert (await speech.state("large"))["state"] != "ready"
    assert asked == []


@pytest.mark.parametrize("choice", [None, "large"])
async def test_a_model_that_is_no_longer_chosen_is_not_downloaded_again(tmp_path, dictation, monkeypatch, choice):
    speech, _ = dictation
    asked = []

    async def install(self):
        asked.append(self)

    monkeypatch.setattr(ModelFiles, "_install", install)
    await speech.select("nano")
    await speech.select(choice)
    (tmp_path / "nano").unlink()
    async with asyncio.timeout(5):
        while (await speech.state("nano"))["state"] != "missing":
            await asyncio.sleep(0.01)
    assert asked == []


async def test_a_choice_during_the_end_of_a_download_counts(tmp_path, monkeypatch):
    model = ModelFiles(tmp_path / "nano", {"file": (10, "0" * 64)}, automatic=False)
    started = []

    async def install(self):
        started.append(True)
        try:
            await asyncio.Event().wait()
        finally:
            await asyncio.sleep(0.05)

    monkeypatch.setattr(ModelFiles, "_install", install)
    speech = SpeechProcess({"nano": model}, files(tmp_path, "vad"), files(tmp_path, "check.wav"))

    async def downloads(count):
        async with asyncio.timeout(5):
            while len(started) < count:
                await asyncio.sleep(0.01)

    try:
        await speech.select("nano")
        await downloads(1)
        await asyncio.gather(speech.select(None), speech.select("nano"))
        await downloads(2)
    finally:
        await speech.close_files()


async def test_an_explicit_request_does_not_wait_after_a_failure(tmp_path, monkeypatch):
    attempts = []

    async def install(self):
        attempts.append(True)
        raise OSError(errno.ENOSPC, "full")

    monkeypatch.setattr(ModelFiles, "_install", install)
    model = ModelFiles(tmp_path / "nano", {"file": (10, "0" * 64)}, automatic=False)
    speech = SpeechProcess({"nano": model}, files(tmp_path, "vad"), files(tmp_path, "check.wav"))
    try:
        for count in (1, 2):
            await speech.select("nano")
            async with asyncio.timeout(5):
                while (await speech.state("nano"))["reason"] != "space":
                    await asyncio.sleep(0.01)
            assert len(attempts) == count
    finally:
        await speech.close_files()


async def test_asking_for_the_state_never_downloads(tmp_path, monkeypatch):
    missing = {"file": (10, "0" * 64)}
    models = {name: ModelFiles(tmp_path / name, missing) for name in ("nano", "large")}
    vad = files(tmp_path, "vad")
    downloads = []

    async def install(self):
        downloads.append(self.directory.name)
        self.directory.mkdir(exist_ok=True)
        (self.directory / ".file.part").write_bytes(b"1234")
        await asyncio.Event().wait()

    monkeypatch.setattr(ModelFiles, "_install", install)
    speech = SpeechProcess(models, vad, files(tmp_path, "check.wav"))

    async def settled(model, state):
        async with asyncio.timeout(5):
            while (current := await speech.state(model))["state"] != state:
                await asyncio.sleep(0.01)
        return current

    try:
        await settled("nano", "missing")
        with pytest.raises(SpeechError, match="loading"):
            await speech.transcribe("nano", WORD, "de", False, present)
        assert downloads == []
        await speech.select("nano")
        async with asyncio.timeout(5):
            while (state := await speech.state("nano"))["present"] != 4 + 3:
                await asyncio.sleep(0.01)
        assert (state["state"], state["size"]) == ("loading", 10 + 3)
        await speech.select("large")
        async with asyncio.timeout(5):
            while downloads != ["nano", "large"]:
                await asyncio.sleep(0.01)
        assert not models["nano"].loading
        await settled("nano", "missing")
        await speech.select(None)
        assert not models["large"].loading
        await settled("large", "missing")
        assert downloads == ["nano", "large"]
        assert await speech.installed() == {}
    finally:
        await speech.close_files()


# ── Routes ──


@pytest.fixture
async def client(dictation, monkeypatch):
    speech, driver = dictation
    monkeypatch.setattr(speech_api, "speech", speech)
    monkeypatch.setattr(main, "speech", speech)
    async with httpx.AsyncClient(transport=httpx.ASGITransport(app=main.app), base_url="http://ml") as http:
        yield http, driver


async def test_routes(client):
    http, _ = client
    answer = await http.post("/speech/recognize", params={"model": "nano", "language": "de"}, content=WORD)
    assert answer.json() == {
        "text": "nano card de 1.5",
        "samples": int(2.5 * RATE),
        "speech": True,
        "incomplete": False,
    }
    state = (await http.get("/speech/state", params={"model": "nano"})).json()
    assert (state["state"], state["runs_on"]["state"]) == ("ready", "gpu")
    assert state["installed"] == {"nano": 4, "large": 5}
    assert (await http.put("/speech/model")).json()["state"] == "off"


@pytest.mark.parametrize(
    ("params", "body", "status", "code"),
    [
        ({"model": "secret"}, WORD, 400, "unknown_model"),
        ({}, WORD, 400, "unknown_model"),
        ({"model": "nano", "language": "secret"}, WORD, 400, "invalid"),
        ({"model": "nano", "final": "secret"}, WORD, 400, "invalid"),
        ({"model": "nano"}, b"odd", 400, "invalid"),
        ({"model": "nano"}, bytes(40 * RATE * 2 + 2), 413, "too_large"),
    ],
)
async def test_invalid_requests_get_a_fixed_code(client, params, body, status, code):
    http, driver = client
    answer = await http.post("/speech/recognize", params=params, content=body)
    assert (answer.status_code, answer.json()) == (status, {"error": code})
    assert driver.starts == []


@pytest.mark.parametrize("action", ["ok", "memory", "broken", "truncated"])
async def test_logs_contain_neither_text_nor_driver_messages(client, capfd, action):
    http, driver = client
    driver.action = action
    log = io.StringIO()
    handler = logging.StreamHandler(log)
    logging.getLogger().addHandler(handler)
    try:
        answer = await http.post("/speech/recognize", params={"model": "nano", "language": "de"}, content=WORD)
    finally:
        logging.getLogger().removeHandler(handler)
    if action == "broken":
        assert (answer.status_code, answer.json()) == (503, {"error": "failed"})
    else:
        assert answer.status_code == 200
    assert ("before the end" in log.getvalue()) == (action == "truncated")
    await asyncio.sleep(0.1)
    written = log.getvalue() + "".join(capfd.readouterr())
    assert "secret" not in written and "nano c" not in written


@pytest.mark.parametrize(("limit", "expected"), [("max 100000", 4), ("300000 100000", 1), ("50000 100000", 1)])
def test_recognition_uses_half_of_the_allowed_cores(monkeypatch, limit, expected):
    monkeypatch.setattr(speech_model.os, "sched_getaffinity", lambda _: set(range(8)), raising=False)
    monkeypatch.setattr(speech_model.Path, "read_text", lambda _: limit)
    assert speech_model.threads() == expected


@pytest.mark.skipif(sys.platform != "linux", reason="Linux wheel")
def test_library_loads_without_a_card():
    import transcribe_cpp

    assert "cpu" in [device.kind for device in transcribe_cpp.backends()]
