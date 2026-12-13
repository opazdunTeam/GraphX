"""Organization discovery against the issuer covered by the prepared KASE PDFs."""

import re
from unicodedata import normalize

SEARCH_VERSION = "kase-issuer-search/1"
TICKER = "KZAP"
_NAMES = ("казатомпром", "kazatomprom")
_DESCRIPTORS = (
    r"национальная атомная компания|national atomic company|joint stock company|"
    r"ао|нак|nac|jsc"
)
_AFFIXES = re.compile(rf"^(?:(?:{_DESCRIPTORS}) )+|(?: (?:{_DESCRIPTORS}))+$")
_TOKEN = re.compile(r"[^\W_]+")


def match_issuer(name: str | None, ticker: str | None) -> str | None:
    if ticker is not None:
        return "ticker" if ticker.strip().upper() == TICKER else None

    words = _TOKEN.findall(normalize("NFKC", name or "").casefold())
    core = _AFFIXES.sub("", " ".join(words))
    if core == TICKER.lower():
        return "ticker"
    if core.replace(" ", "") in _NAMES:
        return "exact_name"

    # Partial and approximate matching applies to the distinctive name alone.
    # An additional business name or incompatible legal form must still rule it out.
    if not core.isalpha() or len(core) < 7:
        return None
    if any(alias.startswith(core) and len(alias) - len(core) <= 4 for alias in _NAMES):
        return "name_prefix"
    for alias in _NAMES:
        limit = 2 if min(len(core), len(alias)) >= 9 else 1
        if abs(len(core) - len(alias)) <= limit and _edit_distance(core, alias) <= limit:
            return "name_typo"
    return None


def _edit_distance(query: str, alias: str) -> int:
    """Count insertions, deletions, substitutions and adjacent transpositions."""
    previous = list(range(len(alias) + 1))
    before_previous = previous
    for i, query_char in enumerate(query, 1):
        current = [i]
        for j, alias_char in enumerate(alias, 1):
            distance = min(
                previous[j] + 1,
                current[j - 1] + 1,
                previous[j - 1] + (query_char != alias_char),
            )
            if i > 1 and j > 1 and query_char == alias[j - 2] and query[i - 2] == alias_char:
                distance = min(distance, before_previous[j - 2] + 1)
            current.append(distance)
        before_previous, previous = previous, current
    return previous[-1]
