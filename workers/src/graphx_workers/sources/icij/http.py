import math
import re
from datetime import UTC, datetime
from email.utils import parsedate_to_datetime
from urllib.request import HTTPRedirectHandler

_ASCTIME_DATE = re.compile(
    r"(?:Mon|Tue|Wed|Thu|Fri|Sat|Sun) [A-Za-z]{3} [ 0-9][0-9] "
    r"[0-9]{2}:[0-9]{2}:[0-9]{2} [0-9]{4}"
)


class NoRedirects(HTTPRedirectHandler):
    def http_error_302(self, *args: object, **kwargs: object) -> None:
        return None

    http_error_301 = http_error_303 = http_error_307 = http_error_308 = http_error_302


def parse_retry_after(value: str | None) -> int | None:
    if value is None:
        return None
    value = value.strip()
    try:
        if value.isascii() and value.isdecimal():
            return max(1, int(value))
        date = parsedate_to_datetime(value)
        if date.tzinfo is None and _ASCTIME_DATE.fullmatch(value):
            date = date.replace(tzinfo=UTC)
        if date.tzinfo is not None:
            return max(1, math.ceil((date - datetime.now(UTC)).total_seconds()))
    except TypeError, ValueError, OverflowError:
        pass
    return None
