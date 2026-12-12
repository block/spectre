package weather

import (
	"database/sql"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/alecthomas/errors"
)

// listLocations reads a user and their saved locations in one statement, where
// the Python service's ORM reads the user and then their locations.
const listLocations = `SELECT u.id, u.name, l.id AS location_id, l.label, l.location, l.created_at
FROM users u LEFT JOIN saved_locations l ON l.user_id = u.id
WHERE u.id = ? ORDER BY l.id`

// Locations serves the locations users save.
type Locations struct {
	database *sql.DB
}

// NewLocations reads saved locations from database.
func NewLocations(database *sql.DB) *Locations {
	return &Locations{database: database}
}

type savedLocation struct {
	ID        int64  `json:"id"`
	Label     string `json:"label"`
	Location  string `json:"location"`
	CreatedAt string `json:"created_at"`
}

type listLocationsResponse struct {
	User struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"user"`
	Locations []savedLocation `json:"locations"`
}

// ListLocations serves GET /v1/users/{user_id}/locations.
func (l *Locations) ListLocations(writer http.ResponseWriter, request *http.Request) {
	userID, ok := parseID(request.PathValue("user_id"))
	if !ok {
		writeError(writer, http.StatusNotFound, "not found")
		return
	}
	response, found, err := l.list(request, userID)
	if err != nil {
		slog.ErrorContext(request.Context(), "Listing saved locations failed", "error", err)
		writeError(writer, http.StatusInternalServerError, "internal error")
		return
	}
	if !found {
		writeError(writer, http.StatusNotFound, "user not found")
		return
	}
	writeJSON(writer, http.StatusOK, response)
}

func (l *Locations) list(request *http.Request, userID int64) (response listLocationsResponse, found bool, err error) {
	ctx := request.Context()
	// The Python service reads in a transaction that it rolls back, and SPECTRE
	// compares transactions too.
	tx, err := l.database.BeginTx(ctx, nil)
	if err != nil {
		return listLocationsResponse{}, false, errors.Wrap(err, "begin transaction")
	}
	defer tx.Rollback() //nolint:errcheck // the transaction only reads
	rows, err := tx.QueryContext(ctx, tagStatement(request, listLocations), userID)
	if err != nil {
		return listLocationsResponse{}, false, errors.Wrap(err, "select saved locations")
	}
	defer rows.Close()
	response.Locations = []savedLocation{}
	for rows.Next() {
		var (
			locationID      sql.NullInt64
			label, location sql.NullString
			createdAt       sql.NullTime
		)
		if err := rows.Scan(&response.User.ID, &response.User.Name, &locationID, &label, &location, &createdAt); err != nil {
			return listLocationsResponse{}, false, errors.Wrap(err, "read saved location")
		}
		found = true
		if locationID.Valid {
			response.Locations = append(response.Locations, savedLocation{
				ID:        locationID.Int64,
				Label:     label.String,
				Location:  location.String,
				CreatedAt: createdAt.Time.Format(isoDateTime),
			})
		}
	}
	return response, found, errors.Wrap(rows.Err(), "read saved locations")
}

// isoDateTime formats a DATETIME as Python's datetime.isoformat does.
const isoDateTime = time.DateOnly + "T" + time.TimeOnly

// parseID accepts the digits that Flask's int route converter accepts.
func parseID(text string) (id int64, ok bool) {
	if text == "" {
		return 0, false
	}
	for _, char := range text {
		if char < '0' || char > '9' {
			return 0, false
		}
	}
	id, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return 0, false
	}
	return id, true
}
