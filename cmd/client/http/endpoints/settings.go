package endpoints

import (
	"net/http"

	"github.com/labstack/echo/v5"

	"github.com/0xB1a60/morodb/pkg/morodb"
)

type ReadSettingsResult struct {
	Compression bool `json:"compression" validate:"required"`
	BlockIndex  bool `json:"block_index" validate:"required"`

	NextCompression *bool `json:"next_compression,omitempty"`
	NextBlockIndex  *bool `json:"next_block_index,omitempty"`
}

// readSettings godoc
//
//	@Summary      Read database settings
//	@Description  Returns the current database settings.
//	@Description  If a settings change has been requested but not yet applied, the pending values are returned
//	@Description  in next_compression and next_block_index. These fields are omitted when no change is pending.
//	@Tags         settings
//	@Produce      json
//	@Success      200  {object}  ReadSettingsResult  "Current settings, plus any pending changes"
//	@Failure      500  {object}  ErrorResponse       "Internal server error"
//	@Router       /database/settings [get]
func (e *Endpoints) readSettings(c *echo.Context) error {
	settings, err := e.db.GetSettings(c.Request().Context())
	if err != nil {
		return respondError(c, err)
	}

	return c.JSON(http.StatusOK, ReadSettingsResult{
		Compression:     settings.Compression,
		BlockIndex:      settings.BlockIndex,
		NextCompression: settings.NextCompression,
		NextBlockIndex:  settings.NextBlockIndex,
	})
}

type ChangeSettings struct {
	Compression *bool `json:"compression"`
	BlockIndex  *bool `json:"block_index"`
}

type ChangeSettingsResult struct {
	Version uint64 `json:"version" validate:"required"`
}

// changeSettings godoc
//
//	@Summary      Change database settings
//	@Description  Changes one or more database settings. Only the fields present in the request body are changed;
//	@Description  omitted or null fields are left untouched.
//	@Description  At least one field must be set, and each one must differ from the pending value, or from the current value when no change is pending.
//	@Description  Setting a field with a pending change back to its current value cancels that change.
//	@Description  Fails while compaction is running; retry once it has finished.
//	@Description  Returns the version assigned to the settings change.
//	@Tags         settings
//	@Accept       json
//	@Produce      json
//	@Param        body  body  ChangeSettings  true  "Settings to change"
//	@Success      200  {object}  ChangeSettingsResult  "Version assigned to the settings change"
//	@Failure      400  {object}  ErrorResponse         "Invalid request body, no setting given, a setting whose pending value (or current, when no change is pending) is already the requested one, or compaction is running"
//	@Failure      500  {object}  ErrorResponse         "Internal server error"
//	@Failure      503  {object}  ErrorResponse         "Retries exhausted; the request may be retried"
//	@Router       /database/settings [patch]
func (e *Endpoints) changeSettings(c *echo.Context) error {
	var cs ChangeSettings
	if err := c.Bind(&cs); err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	opts := make([]morodb.SettingsChangeOption, 0)
	if cs.Compression != nil {
		opts = append(opts, morodb.WithSettingCompression(*cs.Compression))
	}

	if cs.BlockIndex != nil {
		opts = append(opts, morodb.WithSettingBlockIndex(*cs.BlockIndex))
	}

	settings, err := e.db.SetSettings(c.Request().Context(), opts...)
	if err != nil {
		return respondError(c, err)
	}
	return c.JSON(http.StatusOK, ChangeSettingsResult{
		Version: settings.Version,
	})
}
