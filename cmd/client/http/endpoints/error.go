package endpoints

import (
	"errors"
	"log"
	"net/http"

	"github.com/labstack/echo/v5"
	"go.opentelemetry.io/otel/trace"

	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/pkg/morodb"
)

func respondError(c *echo.Context, err error) error {
	return c.JSON(errorStatus(c, err), errorBody(err))
}

// errorStatus returns the status of the error, and logs it when it is an internal one
func errorStatus(c *echo.Context, err error) int {
	status := statusCode(err)
	ctx := c.Request().Context()
	// a request also fails when the client is gone
	if status == http.StatusInternalServerError && ctx.Err() == nil {
		c.Logger().ErrorContext(ctx, "Internal error in http endpoint",
			"method", c.Request().Method,
			"path", c.Path(),
			"err", primitive.ReportSpan(trace.SpanFromContext(ctx), err))
	}
	return status
}

// statusCode is the HTTP status an error returned by the database is reported with
func statusCode(err error) int {
	// a user error, but the request is fine and can be sent again
	if errors.Is(err, morodb.ErrClosed) {
		return http.StatusServiceUnavailable
	}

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

// respondBodyError reports a request body that could not be read
func respondBodyError(c *echo.Context, err error) error {
	// the size of a chunked body is only known while it is read, so the middleware cannot reject it
	if echo.StatusCode(err) == http.StatusRequestEntityTooLarge {
		return echo.ErrStatusRequestEntityTooLarge
	}
	return c.JSON(http.StatusBadRequest, errorBody(err))
}
