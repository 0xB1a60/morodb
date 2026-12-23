package endpoints

import (
	"fmt"
	"strconv"

	"github.com/labstack/echo/v5"
)

const (
	VersionHeader = "X-VERSION"
	ErrorHeader   = "X-ERROR"
)

func boolHeader(c *echo.Context, name string) (bool, error) {
	return parseBool(name, c.Request().Header.Get(name))
}

func parseBool(name string, value string) (bool, error) {
	if len(value) == 0 {
		return false, nil
	}

	v, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("%s must be a boolean", name)
	}
	return v, nil
}

func reVerifyLatestOption[T any](c *echo.Context, opt T) ([]T, error) {
	const reVerifyLatestHeader = "X-RE-VERIFY-LATEST"
	reVerifyLatest, err := boolHeader(c, reVerifyLatestHeader)
	if err != nil {
		return nil, err
	}

	if reVerifyLatest {
		return []T{opt}, nil
	}
	return nil, nil
}
