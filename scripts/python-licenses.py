"""List the licences of every installed Python distribution.

Runs inside the built ML image (python - < scripts/python-licenses.py) and
prints one line per distribution: "<package URL>\t<SPDX expression>\t<source>"
for scripts/check-licenses.py --packages. Standard library only.

The expression comes from, in this order: the License-Expression field
(core metadata 2.4), the licence classifiers (all of them must fit; an unknown one makes
the result NOASSERTION), or a License field that is a
known short name or an SPDX expression joined with AND or OR. Otherwise it is NOASSERTION and the package needs a
look; the raw License field is printed to stderr to help with that.
"""

import importlib.metadata
import re
import sys

CLASSIFIERS = {
    "Academic Free License (AFL)": "AFL-3.0",
    "Apache Software License": "Apache-2.0",
    # The classifier does not say which BSD licence; both are allowed.
    "BSD License": "BSD-3-Clause",
    "Boost Software License 1.0 (BSL-1.0)": "BSL-1.0",
    "GNU Affero General Public License v3": "AGPL-3.0-only",
    "GNU Affero General Public License v3 or later (AGPLv3+)": "AGPL-3.0-or-later",
    "GNU General Public License v2 (GPLv2)": "GPL-2.0-only",
    "GNU General Public License v2 or later (GPLv2+)": "GPL-2.0-or-later",
    "GNU General Public License v3 (GPLv3)": "GPL-3.0-only",
    "GNU General Public License v3 or later (GPLv3+)": "GPL-3.0-or-later",
    "GNU Lesser General Public License v2 (LGPLv2)": "LGPL-2.0-only",
    "GNU Lesser General Public License v2 or later (LGPLv2+)": "LGPL-2.0-or-later",
    "GNU Lesser General Public License v3 (LGPLv3)": "LGPL-3.0-only",
    "GNU Lesser General Public License v3 or later (LGPLv3+)": "LGPL-3.0-or-later",
    "Historical Permission Notice and Disclaimer (HPND)": "HPND",
    "ISC License (ISCL)": "ISC",
    "MIT License": "MIT",
    "MIT No Attribution License (MIT-0)": "MIT-0",
    "Mozilla Public License 2.0 (MPL 2.0)": "MPL-2.0",
    "Python Software Foundation License": "PSF-2.0",
    "The Unlicense (Unlicense)": "Unlicense",
    "Universal Permissive License (UPL)": "UPL-1.0",
    "zlib/libpng License": "Zlib",
}

# License field values seen in practice that name one licence unambiguously.
SHORT_NAMES = {
    "apache 2.0": "Apache-2.0",
    "apache 2.0 license": "Apache-2.0",
    "apache license 2.0": "Apache-2.0",
    "apache license, version 2.0": "Apache-2.0",
    "apache software license": "Apache-2.0",
    "apache-2.0": "Apache-2.0",
    "bsd": "BSD-3-Clause",
    "bsd license": "BSD-3-Clause",
    "bsd-2-clause": "BSD-2-Clause",
    "bsd-3-clause": "BSD-3-Clause",
    "3-clause bsd license": "BSD-3-Clause",
    "new bsd": "BSD-3-Clause",
    "new bsd license": "BSD-3-Clause",
    "isc": "ISC",
    "isc license": "ISC",
    "mit": "MIT",
    "mit license": "MIT",
    "mpl-2.0": "MPL-2.0",
    "psf": "PSF-2.0",
    "psf-2.0": "PSF-2.0",
}


# "MPL-2.0 AND MIT": identifiers joined by AND or OR, optionally in brackets.
_ID = r"\(?[A-Za-z0-9.+-]+\)?"
SPDX_FIELD = re.compile(rf"{_ID}(?: (?:AND|OR) {_ID})+")


def expression_for(meta):
    value = (meta.get("License-Expression") or "").strip()
    if value:
        return value, "expression"
    found = []
    for classifier in meta.get_all("Classifier") or []:
        if not classifier.startswith("License ::"):
            continue
        name = classifier.split("::")[-1].strip()
        if name == "OSI Approved":
            continue  # says nothing about which licence
        if name not in CLASSIFIERS:
            # An unknown licence must be looked at, even next to known ones.
            return "NOASSERTION", "none"
        if CLASSIFIERS[name] not in found:
            found.append(CLASSIFIERS[name])
    if found:
        # Several licence classifiers usually mean that parts of the
        # package carry different licences, so all of them must fit.
        return " AND ".join(found), "classifier"
    raw = (meta.get("License") or "").strip()
    if raw and "\n" not in raw and raw.lower() in SHORT_NAMES:
        return SHORT_NAMES[raw.lower()], "license-field"
    if raw and SPDX_FIELD.fullmatch(raw):
        # An expression written into the old field; an identifier that is
        # no SPDX licence is then rejected by the check, not passed.
        return raw, "license-field"
    return "NOASSERTION", "none"


def main():
    seen = set()
    for dist in importlib.metadata.distributions():
        meta = dist.metadata
        name = re.sub(r"[-_.]+", "-", (meta.get("Name") or "")).lower()
        if not name or name in seen:
            continue
        seen.add(name)
        expression, source = expression_for(meta)
        print(f"pkg:pypi/{name}@{dist.version}\t{expression}\t{source}")
        if source == "none":
            raw = (meta.get("License") or "").strip().splitlines()
            first = raw[0][:120] if raw else ""
            print(f"{name} {dist.version}: License field: {first!r}",
                  file=sys.stderr)


if __name__ == "__main__":
    main()
