"""The forecast endpoint, which reads forecasts from the forecast provider."""

from urllib.parse import quote

import httpx
from flask import Blueprint, Flask, current_app, request

blueprint = Blueprint("forecasts", __name__)


def init_app(app: Flask, url: str, socket: str | None) -> None:
    # Under SPECTRE, the provider is reached through an egress socket, which
    # picks the destination by the request's host.
    transport = httpx.HTTPTransport(uds=socket) if socket else None
    app.extensions["forecasts"] = httpx.Client(base_url=url, transport=transport, timeout=5)


@blueprint.get("/v1/forecast")
def forecast():
    location = request.args.get("location", "")
    if not location:
        return {"error": "location is required"}, 400
    client: httpx.Client = current_app.extensions["forecasts"]
    try:
        response = client.get(
            f"/v1/forecasts/{quote(location, safe='')}",
            headers=[("baggage", value) for value in request.headers.getlist("baggage")],
        )
    except httpx.HTTPError:
        return {"error": "forecast provider unavailable"}, 502
    if response.status_code == 404:
        return {"error": "unknown location"}, 404
    if response.status_code != 200:
        return {"error": "forecast provider unavailable"}, 502
    provided = response.json()["forecast"]
    return {
        "location": provided["location"],
        "days": [
            {
                "date": day["date"],
                "high_c": day["high"]["degrees"],
                "low_c": day["low"]["degrees"],
                "rain_percent": day.get("precipitation_percent", 0),
            }
            for day in provided["days"]
        ],
    }
