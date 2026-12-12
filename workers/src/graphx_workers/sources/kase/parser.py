"""Parse the supported KZAP management-board disclosure and report section."""

import asyncio
import re
import sys
from contextlib import suppress
from dataclasses import dataclass
from datetime import date
from typing import Literal

from graphx_workers.sdk import ErrorCode, PermanentAdapterError

ORGANIZATION = "АО «Национальная атомная компания «Казатомпром»"
TITLE = "Казатомпром объявляет об изменениях в составе правления"
MONTHS = (
    "января",
    "февраля",
    "марта",
    "апреля",
    "мая",
    "июня",
    "июля",
    "августа",
    "сентября",
    "октября",
    "ноября",
    "декабря",
)
DATE = r"(?P<date>[0-9]{1,2} [а-я]+ [0-9]{4}) года"
PERSON = r"[А-ЯЁ][а-яё-]+ [А-ЯЁ][а-яё-]+"
ROLE = r"[^,.]{3,160}"
DISCLOSURE = re.compile(
    rf"(?P<person>{PERSON}), (?P<role>{ROLE}), член правления(?: с [^,.]{{1,40}})?, "
    rf"(?P<action>сложил свои полномочия|был назначен) с {DATE}(?=[ .])"
)
EXPECTED = re.compile(
    rf"Ожидается, что (?P<person>{PERSON}), [^.]{{1,250}}?, "
    rf"будет назначен на должность (?P<role>{ROLE})\."
)
SNAPSHOT = re.compile(
    r"(?m)^4\.5\.2\. Management Board\n"
    r"\(as of 31 December 2021\)\n"
    r"(?P<person>[A-Z][A-Za-z-]+ [A-Z][A-Za-z-]+)\n"
    r"(?P<role>Chairman of the Management Board)\n"
    r"(?=Year of birth\b)"
)


@dataclass(frozen=True)
class RoleStatement:
    kind: Literal["termination", "appointment", "expected", "snapshot"]
    person: str
    role: str
    fragment: str
    date: date | None = None
    raw_date: str | None = None


def format_changed() -> PermanentAdapterError:
    return PermanentAdapterError(
        ErrorCode.SOURCE_FORMAT_CHANGED, "KASE document has an unsupported PDF or page layout"
    )


async def extract_page(content: bytes, page: int) -> str:
    process = await asyncio.create_subprocess_exec(
        sys.executable,
        "-m",
        "graphx_workers.sources.kase.pdf_page",
        str(page),
        stdin=asyncio.subprocess.PIPE,
        stdout=asyncio.subprocess.PIPE,
        stderr=asyncio.subprocess.DEVNULL,
    )
    try:
        output, _ = await process.communicate(content)
    finally:
        if process.returncode is None:
            with suppress(ProcessLookupError):
                process.kill()
            await process.wait()
    if process.returncode != 0:
        raise format_changed()
    return output.decode("utf-8")


def parse_disclosure(text: str) -> tuple[str, str, list[RoleStatement]]:
    lines = [" ".join(line.split()) for line in text.splitlines() if line.strip()]
    text = " ".join(lines)
    header = f"8 апреля 2024, г. Астана, Казахстан {TITLE} {ORGANIZATION}"
    if header not in text:
        raise format_changed()
    statements: list[RoleStatement] = []
    for index in range(1, len(lines)):
        # A factual announcement starts below the matching role heading.
        match = DISCLOSURE.match(" ".join(lines[index : index + 5]))
        if match is None or lines[index - 1].casefold() != match["role"].casefold():
            continue
        day, month, year = match["date"].split()
        try:
            effective = date(int(year), MONTHS.index(month) + 1, int(day))
        except ValueError:
            raise format_changed() from None
        statements.append(
            RoleStatement(
                "termination" if match["action"] == "сложил свои полномочия" else "appointment",
                match["person"],
                match["role"],
                match[0],
                effective,
                match["date"] + " года",
            )
        )
    for match in EXPECTED.finditer(text):
        statements.append(RoleStatement("expected", match["person"], match["role"], match[0]))
    if not {"termination", "expected"} <= {row.kind for row in statements}:
        raise format_changed()
    return ORGANIZATION, header, statements


def validate_annual_cover(text: str) -> None:
    if " ".join(text.split()) not in {
        "1 KAZATOMPROM INTEGRATED ANNUAL REPORT 2021",
        "KAZATOMPROM INTEGRATED ANNUAL REPORT 2021",
    }:
        raise format_changed()


def parse_snapshot(text: str) -> RoleStatement:
    lines = [" ".join(line.split()) for line in text.splitlines() if line.strip()]
    match = SNAPSHOT.search("\n".join(lines))
    if match is None:
        raise format_changed()
    return RoleStatement(
        "snapshot",
        match["person"],
        match["role"],
        match[0].strip(),
        date(2021, 12, 31),
        "31 December 2021",
    )
