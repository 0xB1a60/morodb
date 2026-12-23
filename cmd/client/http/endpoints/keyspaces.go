package endpoints

import (
	"net/http"

	"github.com/labstack/echo/v5"
	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/pkg/morodb"
)

type Keyspace struct {
	Name string `json:"name" validate:"required"`
}

// listKeyspaces godoc
//
//	@Summary      List keyspaces
//	@Description  Returns all keyspaces. Set the X-RE-VERIFY-LATEST header to force the server to confirm
//	@Description  the latest state before responding.
//	@Tags         keyspaces
//	@Produce      json
//	@Param        X-RE-VERIFY-LATEST  header  bool  false  "Re-check after reading that the result is the latest state, can be slow while there are many writes"  default(false)
//	@Success      200  {array}   Keyspace       "List of keyspaces"
//	@Failure      400  {object}  ErrorResponse  "Invalid options or user error"
//	@Failure      500  {object}  ErrorResponse  "Internal server error"
//	@Router       /keyspaces [get]
func (e *Endpoints) listKeyspaces(c *echo.Context) error {
	opts, err := reVerifyLatestOption(c, morodb.WithListKeyspacesReVerifyLatest())
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	keyspaces, err := e.db.ListKeyspaces(c.Request().Context(), opts...)
	if err != nil {
		return respondError(c, err)
	}

	return c.JSON(http.StatusOK, lo.Map(keyspaces, func(item morodb.Keyspace, index int) Keyspace {
		return Keyspace{
			Name: item.Name,
		}
	}))
}
