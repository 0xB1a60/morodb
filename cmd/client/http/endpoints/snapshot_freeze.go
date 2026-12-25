package endpoints

import (
	"net/http"

	"github.com/labstack/echo/v5"

	"github.com/0xB1a60/morodb/cmd/client/listing"
)

// removeSnapshotFreeze godoc
//
//	@Summary      Release a frozen snapshot
//	@Description  Releases a snapshot that was held open by a `freeze` listing (see the snapshot parameter of the list endpoint).
//	@Description  Use this to free the snapshot early if you stop paginating before the last page.
//	@Description  Snapshots are released automatically when the last page is read.
//	@Description  A freeze is held by every instance it was used on, so the request must reach one of them,
//	@Description  and only that instance releases it. The others release it once it expires.
//	@Tags         snapshots
//	@Produce      json
//	@Param        id  path  string  true  "ID of the frozen snapshot (from the X-SNAPSHOT-FROZEN-ID response header)"
//	@Success      200                           "Snapshot released"
//	@Failure      400  {object}  ErrorResponse  "User error (e.g. unknown or already released snapshot ID)"
//	@Failure      500  {object}  ErrorResponse  "Internal server error"
//	@Router       /snapshot/{id} [delete]
func (e *Endpoints) removeSnapshotFreeze(c *echo.Context) error {
	const idPathParam = "id"
	snapshot, err := listing.ParseSnapshot(c.Param(idPathParam))
	if err != nil {
		return respondError(c, err)
	}

	if err = e.db.RemoveSnapshotFreeze(c.Request().Context(), *snapshot); err != nil {
		return respondError(c, err)
	}

	return c.NoContent(http.StatusOK)
}
