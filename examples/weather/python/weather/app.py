"""Builds the Flask app, configured from the environment."""

import os

from flask import Flask

from weather import db, forecasts, locations


def create_app() -> Flask:
    app = Flask(__name__)
    db.init_app(app, os.environ["WEATHER_DATABASE_URL"])
    forecasts.init_app(
        app,
        os.environ["WEATHER_FORECASTS_URL"],
        os.environ.get("WEATHER_FORECASTS_SOCKET"),
    )
    app.register_blueprint(forecasts.blueprint)
    app.register_blueprint(locations.blueprint)

    @app.errorhandler(404)
    def not_found(_error):
        return {"error": "not found"}, 404

    return app
