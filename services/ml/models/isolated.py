"""Helpers that run inside an isolated model process, never in the service."""

import ctypes
import os
import re
import signal
import sys
from pathlib import Path
from typing import BinaryIO


def die_with_parent(parent: int) -> None:
    # Linux containers: kill even during native startup or a hung inference.
    # Check for parent death in the gap between exec and prctl as well.
    if sys.platform == "linux":
        pr_set_pdeathsig = 1
        if ctypes.CDLL(None).prctl(pr_set_pdeathsig, signal.SIGKILL, 0, 0, 0) != 0 or os.getppid() != parent:
            sys.exit(1)


def reserve_output() -> BinaryIO:
    # Reserve the pipe for results, even if a native library writes to stdout.
    output = os.fdopen(os.dup(1), "wb")
    os.dup2(2, 1)
    return output


def _card_name(vendor: str, device: str) -> str:
    # PCI names come from the image, never from driver error messages.
    brand = {"1002": "AMD", "8086": "Intel"}[vendor]
    database = Path("/usr/share/misc/pci.ids")
    if database.is_file():
        with database.open(errors="replace") as lines:
            in_vendor = False
            for line in lines:
                if line[:1].isalnum():
                    if in_vendor:
                        break
                    in_vendor = line.startswith(vendor + " ")
                if in_vendor and line.startswith("\t" + device + " "):
                    return f"{brand} {line[5:].strip()}"[:120]
    return f"{brand} {device}"


def select_card(device: str) -> tuple[str, str]:
    """Limit the drivers to this card. Return its PCI address and name."""
    if not re.fullmatch(r"/dev/dri/renderD[0-9]+", device) or not Path(device).is_char_device():
        raise PermissionError("Invalid render device")
    with open(device, "r+b", buffering=0):
        pass
    card = Path("/sys/class/drm") / Path(device).name / "device"
    vendor = card.joinpath("vendor").read_text().strip().removeprefix("0x")
    if vendor not in {"1002", "8086"}:
        raise PermissionError("Unsupported render device")
    pci = card.resolve(strict=True).name
    # The native libraries enumerate adapters on their own. Expose only the
    # chosen PCI device and only hardware drivers to that enumeration.
    os.environ["DRI_PRIME"] = "pci-" + pci.replace(":", "_").replace(".", "_") + "!"
    drivers = Path("/usr/share/vulkan/icd.d")
    manifests = sorted(drivers.glob("radeon_icd*.json" if vendor == "1002" else "intel*_icd*.json"))
    if not manifests:
        raise PermissionError("No matching Vulkan driver")
    os.environ["VK_DRIVER_FILES"] = os.pathsep.join(map(str, manifests))
    return pci, _card_name(vendor, card.joinpath("device").read_text().strip().removeprefix("0x"))


def hide_cards() -> None:
    """Keep a library that loads every driver away from a broken one."""
    os.environ["VK_DRIVER_FILES"] = "/dev/null"


def check_opened_card(device: str) -> None:
    descriptors = (p.resolve() for p in Path("/proc/self/fd").iterdir())
    opened = {p for p in descriptors if p.name.startswith("renderD")}
    if opened != {Path(device)}:
        raise PermissionError("Unexpected render device")


def failure(exc: Exception) -> bytes:
    """Only these codes leave the process, never a driver message."""
    message = str(exc).lower().replace("_", " ")
    if isinstance(exc, OSError):
        return b"access"
    if isinstance(exc, MemoryError) or any(
        t in message
        for t in (
            "out of memory",
            "out of device memory",
            "bad alloc",
            "outofmemory",
            "failed to allocate",
            "failed to create gpu buffer",
            "memory allocation failed",
        )
    ):
        return b"memory"
    return b"check" if isinstance(exc, ValueError) else b"unknown"
