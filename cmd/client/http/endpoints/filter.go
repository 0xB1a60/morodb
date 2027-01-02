package endpoints

import (
	"fmt"
	"net/http"

	"github.com/labstack/echo/v5"

	"github.com/0xB1a60/morodb/pkg/jqf"
)

var errNoFilter = fmt.Errorf("filter is required in the body")

// filterBody is the body of a QUERY request, for filters that are too long for a URL. Swagger 2.0 cannot describe it
type filterBody struct {
	Filter string `json:"filter"`
}

// filterFromRequest returns the filter of a QUERY request from its body, and of every other from the query, where it is
// optional. When it is invalid, the response is already sent and false is returned
func filterFromRequest(c *echo.Context) (*jqf.Filter, bool, error) {
	if c.Request().Method == echo.QUERY {
		return filterFromBody(c)
	}

	filter, err := filterFromQuery(c)
	if err != nil {
		return nil, false, c.JSON(http.StatusBadRequest, errorBody(err))
	}
	return filter, true, nil
}

// filterFromBody is filterFromRequest for a body, which must have a filter
func filterFromBody(c *echo.Context) (*jqf.Filter, bool, error) {
	var body filterBody
	if err := c.Bind(&body); err != nil {
		return nil, false, respondBodyError(c, err)
	}
	// otherwise a misspelled field would return everything
	if body.Filter == "" {
		return nil, false, c.JSON(http.StatusBadRequest, errorBody(errNoFilter))
	}

	filter, err := jqf.Parse(body.Filter)
	if err != nil {
		return nil, false, c.JSON(http.StatusBadRequest, errorBody(fmt.Errorf("parsing filter: %w", err)))
	}
	return filter, true, nil
}
