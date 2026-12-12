import { egress } from "spectre";

// SQLAlchemy inspects the server when it first connects, without a request ID.
// SPECTRE never pairs its reads of settings, so only these need ignoring.
egress.mysql.statement("SELECT VERSION()").ignore();
egress.mysql.statement("SELECT DATABASE()").ignore();

interface RefUser {
  id: string;
  name: string;
}

interface RefSavedLocation {
  id: string;
  user_id: string;
  label: string;
  location: string;
  created_at: string;
}

interface CandUserLocation {
  id: string;
  name: string;
  location_id: string | null;
  label: string | null;
  location: string | null;
  created_at: string | null;
}

const refUser = "SELECT users.id, users.name FROM users WHERE users.id = ?";
const refLocations = `SELECT saved_locations.id, saved_locations.user_id, saved_locations.label,
  saved_locations.location, saved_locations.created_at FROM saved_locations
  WHERE ? = saved_locations.user_id ORDER BY saved_locations.id`;
const candUserLocations = `SELECT u.id, u.name, l.id AS location_id, l.label, l.location, l.created_at
  FROM users u LEFT JOIN saved_locations l ON l.user_id = u.id
  WHERE u.id = ? ORDER BY l.id`;

// SQLAlchemy loads the user, then lazily loads their locations. The Go service
// joins them in one statement, so its rows are built from the reference's two replies.
egress.mysql
  .statement<CandUserLocation>(candUserLocations)
  .replaces<[RefUser, RefSavedLocation]>(refUser, refLocations)
  .using(([id], [userOf, locationsOf]) => {
    const rows: CandUserLocation[] = [];
    for (const found of userOf(id)) {
      const saved = locationsOf(found.id);
      if (saved.length === 0) {
        rows.push({ ...found, location_id: null, label: null, location: null, created_at: null });
      }
      for (const { id: location_id, label, location, created_at } of saved) {
        rows.push({ ...found, location_id, label, location, created_at });
      }
    }
    return rows;
  });
