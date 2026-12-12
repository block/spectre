"""Endpoints for the locations a user saves."""

from flask import Blueprint, request

from weather.db import session
from weather.models import SavedLocation, User

blueprint = Blueprint("locations", __name__)


@blueprint.get("/v1/users/<int:user_id>/locations")
def list_locations(user_id: int):
    with session() as db:
        user = db.get(User, user_id)
        if user is None:
            return {"error": "user not found"}, 404
        return {
            "user": {"id": user.id, "name": user.name},
            "locations": [saved.to_json() for saved in user.locations],
        }


@blueprint.post("/v1/users/<int:user_id>/locations")
def save_location(user_id: int):
    body = request.get_json(silent=True) or {}
    label, location = body.get("label"), body.get("location")
    if not isinstance(label, str) or not label or not isinstance(location, str) or not location:
        return {"error": "label and location are required"}, 400
    with session() as db:
        user = db.get(User, user_id)
        if user is None:
            return {"error": "user not found"}, 404
        saved = SavedLocation(user=user, label=label, location=location)
        db.add(saved)
        db.commit()
        return saved.to_json(), 201
