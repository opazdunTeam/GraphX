"""Synthetic text-layer PDFs for the KASE vertical slice."""

from pathlib import Path

from pypdf import PdfWriter
from pypdf.generic import DecodedStreamObject, DictionaryObject, NameObject

from graphx_workers.sources.kase.adapter import ANNUAL, NOTICE

NOTICE_TEXT = """8 апреля 2024, г. Астана, Казахстан
Казатомпром объявляет об изменениях в составе правления
АО «Национальная атомная компания «Казатомпром»
Директор по кадрам
Иван Примеров, директор по кадрам, член правления с мая
2021 года, сложил свои полномочия с 3 апреля 2024 года.
Директор по закупкам
Пётр Макетов, директор по закупкам, член правления, был назначен с 4 апреля 2024 года.
Ожидается, что Олег Тестов, член правления Компании, будет назначен на
должность директора по развитию."""

ANNUAL_TEXT = """4.5.2. Management Board
(as of 31 December 2021)
Alice Example
Chairman of the Management Board
Year of birth 1900
Professional experience 2020 – present – NAC Kazatomprom JSC."""


def _pdf(path: Path, page_number: int, text: str, *, cover: str | None = None) -> None:
    writer = PdfWriter()
    for _ in range(page_number):
        writer.add_blank_page(width=595, height=842)
    if cover is not None:
        _write_page(writer, 1, cover)
    _write_page(writer, page_number, text)
    writer.write(path)


def _write_page(writer: PdfWriter, page_number: int, text: str) -> None:
    page = writer.pages[page_number - 1]
    codes = sorted(set(text.replace("\n", "").encode("cp1251")))
    mappings = "\n".join(
        f"<{code:02X}><{ord(bytes([code]).decode('cp1251')):04X}>" for code in codes
    )
    cmap = DecodedStreamObject()
    cmap.set_data(
        (
            "begincmap\n1 begincodespacerange\n<00><FF>\nendcodespacerange\n"
            f"{len(codes)} beginbfchar\n{mappings}\nendbfchar\nendcmap"
        ).encode("ascii")
    )
    font = DictionaryObject(
        {
            NameObject("/Type"): NameObject("/Font"),
            NameObject("/Subtype"): NameObject("/Type1"),
            NameObject("/BaseFont"): NameObject("/Helvetica"),
        }
    )
    font[NameObject("/ToUnicode")] = cmap
    page[NameObject("/Resources")] = DictionaryObject(
        {NameObject("/Font"): DictionaryObject({NameObject("/F1"): font})}
    )
    content = DecodedStreamObject()
    lines = "\n".join(f"<{line.encode('cp1251').hex()}> Tj T*" for line in text.splitlines())
    content.set_data(f"BT /F1 9 Tf 11 TL 25 800 Td\n{lines}\nET".encode("ascii"))
    page.replace_contents(content)


def write_kase_fixture(directory: Path) -> None:
    directory.mkdir()
    _pdf(directory / NOTICE.filename, NOTICE.page, NOTICE_TEXT)
    _pdf(
        directory / ANNUAL.filename,
        ANNUAL.page,
        ANNUAL_TEXT,
        cover="KAZATOMPROM\nINTEGRATED ANNUAL REPORT 2021",
    )
