package endpoints

import (
	"errors"
	"log"
	"net/http"

	"github.com/labstack/echo/v5"

	"github.com/0xB1a60/morodb/pkg/morodb"
)

func respondError(c *echo.Context, err error) error {
	return c.JSON(statusCode(err), errorBody(err))
}

// statusCode is the HTTP status an error returned by the database is reported with
func statusCode(err error) int {
	if dbErr, ok := errors.AsType[*morodb.Error](err); ok {
		switch {
		case dbErr.IsUser():
			return http.StatusBadRequest
		case dbErr.IsPreconditionFailed():
			return http.StatusPreconditionFailed
		case dbErr.IsRetriesExhausted():
			return http.StatusServiceUnavailable
		default:
			// not reachable
			log.Fatalf("BUG: unknown error: %v", err)
		}
	}
	return http.StatusInternalServerError
}
