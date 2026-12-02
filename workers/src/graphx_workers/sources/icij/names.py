"""Bounded name variants for ICIJ discovery. Each match is a source candidate."""

import re
import string
from dataclasses import dataclass
from unicodedata import category, normalize

NAME_SEARCH_VERSION = "icij-name-search/1.2.0"
_MAX_COMPONENTS = 6
_MAX_COMPONENT_LENGTH = 32
_MAX_NAME_LENGTH = 192
_MAX_FUZZY_LENGTH = 72
_CYRILLIC = "абвгдеёжзийклмнопрстуфхцчшщъыьэюя"
_TRANSLITERATE = str.maketrans(
    dict(
        zip(
            _CYRILLIC,
            (
                "a",
                "b",
                "v",
                "g",
                "d",
                "e",
                "yo",
                "zh",
                "z",
                "i",
                "y",
                "k",
                "l",
                "m",
                "n",
                "o",
                "p",
                "r",
                "s",
                "t",
                "u",
                "f",
                "kh",
                "ts",
                "ch",
                "sh",
                "shch",
                "",
                "y",
                "",
                "e",
                "yu",
                "ya",
            ),
            strict=True,
        )
    )
)
_PATRONYMIC = re.compile(r"[a-z]{2,}(?:ovich|evich|ovna|evna|ichna)")
_SHORT_PATRONYMICS = frozenset({"ilyich", "ilich", "kuzmich", "lukich", "nikitich", "savvich"})
_JOINERS = str.maketrans("", "", "-'’")
_LATIN_EQUIVALENTS = str.maketrans(
    {"ð": "d", "þ": "th", "æ": "ae", "ø": "o", "ł": "l", "œ": "oe", "đ": "d"}
)
_VOWEL_GLIDE = re.compile(r"y(?=[aeiou])")
_ROUNDED_DIPHTHONG = re.compile(r"au|ou|oy")


@dataclass(frozen=True, slots=True)
class NameForm:
    original: tuple[str, ...]
    folded: tuple[str, ...]
    without_patronymic: bool = False

    @property
    def key(self) -> str:
        return " ".join(sorted(self.folded))


def _fold(component: str, *, extended_latin: bool) -> str:
    if extended_latin:
        component = component.translate(_LATIN_EQUIVALENTS)
    transliterated = normalize("NFD", component.translate(_TRANSLITERATE))
    plain = "".join(char for char in transliterated if not category(char).startswith("M"))
    return plain.replace("x", "ks")


def name_forms(normalized_name: str, *, extended_latin: bool) -> tuple[NameForm, ...]:
    if len(normalized_name) > _MAX_NAME_LENGTH:
        return ()
    original = tuple(normalized_name.replace(",", " ").split())
    if not 2 <= len(original) <= _MAX_COMPONENTS:
        return ()
    components = tuple(component.translate(_JOINERS) for component in original)
    if any(
        not component
        or not component[0].isalpha()
        or any(not char.isalpha() and not category(char).startswith("M") for char in component)
        for component in components
    ):
        return ()
    folded = tuple(_fold(component, extended_latin=extended_latin) for component in components)
    if any(
        not (component.isascii() and 2 <= len(component) <= _MAX_COMPONENT_LENGTH)
        for component in folded
    ):
        return ()
    if any(
        any(char in _CYRILLIC for char in component)
        and any(char in string.ascii_lowercase for char in normalize("NFD", component))
        for component in components
    ):
        return ()
    full = NameForm(original, folded)
    if len(folded) == 3:
        patronymics = [
            index
            for index, name in enumerate(folded)
            if _PATRONYMIC.fullmatch(name) or name in _SHORT_PATRONYMICS
        ]
        if len(patronymics) == 1:
            i = patronymics[0]
            return full, NameForm(
                original[:i] + original[i + 1 :], folded[:i] + folded[i + 1 :], True
            )
    return (full,)


def partial_forms(form: NameForm) -> dict[str, NameForm]:
    """Keep two distinct components of at least three letters each."""
    pairs: tuple[NameForm, ...]
    if len(form.folded) == 2:
        pairs = (form,)
    elif len(form.folded) == 3:
        pairs = tuple(
            NameForm(
                form.original[:i] + form.original[i + 1 :], form.folded[:i] + form.folded[i + 1 :]
            )
            for i in range(3)
        )
    else:
        return {}
    return {
        pair.key: pair
        for pair in pairs
        if min(map(len, pair.folded)) >= 3 and len(set(pair.folded)) == 2
    }


def _phonetic_component(component: str) -> str:
    # A palatal glide may appear in Cyrillic phonetic spelling of a foreign vowel.
    # Rounded diphthongs also have several written approximations across languages.
    return _ROUNDED_DIPHTHONG.sub("o", _VOWEL_GLIDE.sub("", component))


def phonetic_keys(form: NameForm) -> list[str]:
    """Require the full phonetic signature and one unchanged name component."""
    if not 2 <= len(form.folded) <= 4 or sum(map(len, form.folded)) > _MAX_FUZZY_LENGTH:
        return []
    phonetic = tuple(map(_phonetic_component, form.folded))
    if min(map(len, phonetic)) < 4 or len(set(phonetic)) < 2:
        return []
    signature = " ".join(sorted(phonetic))
    return [f"{anchor}|{signature}" for anchor in sorted(set(form.folded))]


def fuzzy_keys(form: NameForm) -> list[str]:
    """Generate one-edit variants of a single token, retaining the other tokens."""
    if sum(map(len, form.folded)) > _MAX_FUZZY_LENGTH:
        return []
    keys: set[str] = set()
    for token_index, token in enumerate(form.folded):
        if len(token) < 4:
            continue
        remaining = form.folded[:token_index] + form.folded[token_index + 1 :]
        for i in range(len(token) + 1):
            before, after = token[:i], token[i:]
            edits = {before + letter + after for letter in string.ascii_lowercase}
            if after:
                edits.add(before + after[1:])
                edits.update(before + letter + after[1:] for letter in string.ascii_lowercase)
            if len(after) > 1:
                edits.add(before + after[1] + after[0] + after[2:])
            keys.update(" ".join(sorted((*remaining, edit))) for edit in edits)
    keys.discard(form.key)
    return sorted(keys)


def match_methods(
    query: NameForm,
    candidate: NameForm,
    *,
    fuzzy: bool,
    omitted_component: bool = False,
    phonetic: bool = False,
) -> tuple[str, ...]:
    methods = []
    query_cyrillic = any(char in _CYRILLIC for token in query.original for char in token)
    candidate_cyrillic = any(char in _CYRILLIC for token in candidate.original for char in token)
    if query_cyrillic != candidate_cyrillic:
        methods.append("transliteration")
    elif not fuzzy and not phonetic and sorted(query.original) != sorted(candidate.original):
        methods.append("spelling_variant")
    query_order, candidate_order = query.folded, candidate.folded
    if phonetic:
        query_order = tuple(map(_phonetic_component, query_order))
        candidate_order = tuple(map(_phonetic_component, candidate_order))
    differences = sum(a != b for a, b in zip(query_order, candidate_order, strict=True))
    if differences > int(fuzzy):
        methods.append("component_order")
    if query.without_patronymic or candidate.without_patronymic:
        methods.append("without_patronymic")
    if fuzzy:
        methods.append("one_edit")
    if omitted_component:
        methods.append("omitted_component")
    if phonetic:
        methods.append("phonetic_variant")
    return tuple(methods) or ("spelling_variant",)
