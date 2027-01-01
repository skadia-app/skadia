"""Removes hesitation sounds from recognized text."""

import re

# Only sounds that are not a word in the language. "hm" stays, it also
# abbreviates meters of elevation. "um" is a German word, "uh huh" and the
# Spanish "eh" at the end of a sentence are answers.
FILLERS = {
    "de": r"ä+h+m*|ö+h+m*|u+hm+|hmm+",
    "en": r"u+h+m*(?!\s+huh)|(?!(?-i:UM)\b)u+mm*|erm+|hmm+",
    "fr": r"e+u+h+m*|heu+|hmm+",
    "it": r"e+hm+|u+hm+|hmm+",
    "es": r"e+h+m+|e+h+(?!\s*(?:\.|$))|u+hm+|hmm+",
}
ANY_LANGUAGE = r"ä+h+m*|ö+h+m*|e+u+h+m*|e+hm+|u+hm+|erm+|hmm+"
# German needs the comma before these words, also without the sound.
CONJUNCTION = re.compile(
    r"(?:dass|weil|wenn|ob|obwohl|aber|sondern|denn|damit|sodass|bevor|nachdem|während)\b", re.IGNORECASE
)
SENTENCE_END = (".", "!", "?", "…", ":")


def remove_fillers(text: str, language: str) -> str:
    fillers = FILLERS.get(language, ANY_LANGUAGE)
    # A sound with its own question or exclamation mark is an answer. Leave
    # hyphenated words alone, too.
    pattern = re.compile(rf"(?<![\w-])(?:{fillers})(?![\w-]|\s*[?!])", re.IGNORECASE)
    while match := pattern.search(text):
        text = _without(text[: match.start()].rstrip(), match.group(), text[match.end() :].lstrip())
    return text.strip()


def _without(before: str, filler: str, after: str) -> str:
    opens = not before or before.endswith(SENTENCE_END)
    if after.startswith(","):
        # The pair of commas belongs to the sound.
        after = after[1:].lstrip()
        if not CONJUNCTION.match(after):
            before = before.removesuffix(",")
    elif after.startswith(("...", "…")) and opens:
        after = after.lstrip(".…").lstrip()
    elif after.startswith((".", ";", "–", "—", "- ")) and opens:
        after = after[1:].lstrip()
    elif before.endswith("(") and after.startswith(")"):
        before, after = before[:-1].rstrip(), after[1:].lstrip()
    elif not after or after.startswith((".", ";", ":")):
        before = before.removesuffix(",")
    if opens and filler[0].isupper():
        after = after[:1].upper() + after[1:]
    space = " " if before and after and after[0] not in ".,;:…" else ""
    return before + space + after
