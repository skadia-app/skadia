#!/bin/bash
# Usage: skadia-url-handler.sh install https://app.example.invalid | uninstall
# Encode the entire source URL as the single query value in skadia://import?url=...
set -euo pipefail
: "${HOME:?Missing home directory}"

applications="$HOME/.local/share/applications"
desktop="$applications/skadia-import.desktop"
handler="$HOME/.local/share/skadia/import-url.py"

case "${1:-}" in
  install)
    if [[ $# != 2 || ! $HOME =~ ^/[[:alnum:]_./\ -]+$ ]]; then
      echo "Expected an instance origin and a supported absolute home directory." >&2
      exit 1
    fi
    origin=${2%/}
    mkdir -p "$applications" "${handler%/*}"
    temp=$(mktemp "$handler.XXXXXX")
    trap 'rm -f -- "$temp"' EXIT
    cat > "$temp" <<'PY'
import re
import subprocess
import sys
from urllib.parse import unquote, urlencode, urlsplit


def check_origin(origin):
    # This value also appears verbatim in a quoted desktop argument.
    if not re.fullmatch(
        r"https?://(?:[a-zA-Z0-9.-]+|\[[a-fA-F0-9:]+\])(?::[0-9]+)?", origin
    ):
        raise ValueError
    parsed = urlsplit(origin)
    if parsed.port == 0 or not parsed.hostname:
        raise ValueError
    if parsed.scheme == "http" and parsed.hostname not in (
        "localhost",
        "127.0.0.1",
        "::1",
    ):
        raise ValueError


def import_url(link):
    prefix = "skadia://import?url="
    if not link.startswith(prefix) or "&" in link or "#" in link:
        raise ValueError
    value = link[len(prefix) :]
    # Preserve escapes and literal plus signs in legacy, unwrapped HTTP URLs.
    source = (
        value
        if value[:8].lower().startswith(("https://", "http://"))
        else unquote(value, errors="strict")
    )
    if re.search(r"[\s\\\x00-\x1f\x7f]|%(?![0-9a-fA-F]{2})", source):
        raise ValueError
    parsed = urlsplit(source)
    if (
        parsed.scheme not in ("http", "https")
        or not parsed.hostname
        or "@" in parsed.netloc
        or parsed.port == 0
    ):
        raise ValueError
    return "/import/url?" + urlencode({"url": source})


try:
    check_origin(sys.argv[1])
    if len(sys.argv) == 2:  # Validate the instance before installing either file.
        sys.exit(0)
    if len(sys.argv) != 3:
        raise ValueError
    destination = sys.argv[1] + import_url(sys.argv[2])
    result = subprocess.run(
        ["xdg-open", destination], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL
    )
    sys.exit(result.returncode)
except (IndexError, ValueError, OSError):
    sys.exit("Invalid instance or import link, or unable to open the browser.")
PY
    python3 -I "$temp" "$origin"
    mv -f -- "$temp" "$handler"
    cat > "$desktop" <<DESKTOP
[Desktop Entry]
Type=Application
Name=Skadia Import
Exec=python3 -I "$handler" "$origin" %u
MimeType=x-scheme-handler/skadia;
NoDisplay=true
DESKTOP
    xdg-mime default skadia-import.desktop x-scheme-handler/skadia
    echo "skadia:// URL-Schema registriert"
    ;;
  uninstall)
    rm -f -- "$desktop" "$handler"
    echo "skadia:// URL-Schema entfernt"
    ;;
  *)
    echo "Usage: $0 install <instance-origin> | uninstall" >&2
    echo "After updating, run install again to replace an existing desktop registration, or uninstall to remove it." >&2
    exit 1
    ;;
esac
update-desktop-database "$applications/" 2>/dev/null || true
