"""Extract a single bounded page from an operator-staged PDF."""

import sys
from io import BytesIO

MAX_PDF_BYTES = 16 * 1024 * 1024
MAX_PAGE_CHARS = 64 * 1024
MAX_STREAM_BYTES = 2 * 1024 * 1024
MAX_ADDRESS_SPACE_BYTES = 256 * 1024 * 1024


def main() -> int:
    if sys.platform == "linux":
        import resource

        soft, hard = resource.getrlimit(resource.RLIMIT_AS)
        limit = (
            MAX_ADDRESS_SPACE_BYTES
            if soft == resource.RLIM_INFINITY
            else min(soft, MAX_ADDRESS_SPACE_BYTES)
        )
        resource.setrlimit(resource.RLIMIT_AS, (limit, hard))

    from pypdf import PdfReader, overwrite_configuration

    overwrite_configuration(
        disable_legacy_handling=True,
        maximum_declared_stream_length=MAX_PDF_BYTES,
        array_based_stream_maximum_output_length=MAX_STREAM_BYTES,
        lzw_maximum_output_length=MAX_STREAM_BYTES,
        run_length_maximum_output_length=MAX_STREAM_BYTES,
        zlib_maximum_output_length=MAX_STREAM_BYTES,
        brotli_maximum_output_length=MAX_STREAM_BYTES,
        stream_decoding_work_maximum_length=4 * MAX_STREAM_BYTES,
        stream_parsing_work_maximum_count=100_000,
        page_tree_maximum_entries=1_000,
        page_tree_maximum_page_entries=10_000,
        page_tree_maximum_depth=20,
        xform_maximum_invocations_per_extraction=100,
    )

    page_number = int(sys.argv[1])
    content = sys.stdin.buffer.read(MAX_PDF_BYTES + 1)
    if len(content) > MAX_PDF_BYTES or not content.startswith(b"%PDF-"):
        return 1
    reader = PdfReader(
        BytesIO(content),
        strict=True,
        xref_stream_maximum_entries=50_000,
        xref_rebuild_maximum_entries=50_000,
    )
    if reader.is_encrypted or not 1 <= page_number <= len(reader.pages) <= 400:
        return 1
    page = reader.pages[page_number - 1]
    stream = page.get_contents()
    if stream is None or len(stream.get_data()) > MAX_STREAM_BYTES:
        return 1
    text = page.extract_text()
    if not text.strip() or len(text) > MAX_PAGE_CHARS or "\x00" in text:
        return 1
    sys.stdout.buffer.write(text.encode("utf-8"))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
