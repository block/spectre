"""Database sessions, with each statement tagged with its SPECTRE request ID."""

import re

from flask import Flask, current_app, has_request_context, request
from sqlalchemy import create_engine, event
from sqlalchemy.orm import Session, sessionmaker

# SPECTRE pairs the statements of the reference and candidate by the request ID
# that ingress adds to the request's baggage.
_REQUEST_ID = re.compile(r"(?:^|,)\s*spectre_request_id\s*=\s*(srid_[0-9a-z]+)")


def init_app(app: Flask, url: str) -> None:
    # Pings each pooled connection before use, so a restarted proxy or server
    # does not fail the next request.
    engine = create_engine(url, pool_pre_ping=True)
    event.listen(engine, "before_cursor_execute", _tag_statement, retval=True)
    app.extensions["sessions"] = sessionmaker(engine)


def session() -> Session:
    return current_app.extensions["sessions"]()


def request_id() -> str | None:
    if not has_request_context():
        return None
    match = _REQUEST_ID.search(",".join(request.headers.getlist("baggage")))
    return match.group(1) if match else None


def _tag_statement(_conn, _cursor, statement, parameters, _context, _executemany):
    if found := request_id():
        statement = f"{statement} /* {found} */"
    return statement, parameters
