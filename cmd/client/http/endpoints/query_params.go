package endpoints

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/labstack/echo/v5"
	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

// rejectInvalidQuery fails a request whose query cannot be parsed. The parameters that cannot be are otherwise ignored,
// so a write would lose its condition, and a watch of specific keys would become a watch of everything
func rejectInvalidQuery(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		if _, err := url.ParseQuery(c.Request().URL.RawQuery); err != nil {
			return c.JSON(http.StatusBadRequest, errorBody(fmt.Errorf("parsing query: %w", err)))
		}
		return next(c)
	}
}

func boolQueryParam(c *echo.Context, key string) (bool, error) {
	return parseBool(key, c.QueryParam(key))
}

func uint64QueryParamWithDefault(c *echo.Context, key string, defaultValue uint64) (uint64, error) {
	val, err := uint64QueryParam(c, key)
	if err != nil || val == nil {
		return defaultValue, err
	}
	return *val, nil
}

func uint64QueryParam(c *echo.Context, key string) (*uint64, error) {
	raw := c.QueryParam(key)
	if len(raw) == 0 {
		return nil, nil
	}

	val, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("%s must be an unsigned integer: %w", key, err)
	}
	return &val, nil
}

func choiceQueryParam(c *echo.Context, key string, allowedValues []string) (*string, error) {
	raw := c.QueryParam(key)
	if len(raw) == 0 {
		return nil, nil
	}

	if slices.Contains(allowedValues, raw) {
		return &raw, nil
	}
	return nil, fmt.Errorf("%s must be one of %s", key, strings.Join(allowedValues, ", "))
}

// kvsFromQuery reads every query parameter as a keyspace, and its values as keys in it
func kvsFromQuery(c *echo.Context) []types.KVGet {
	kvs := make([]types.KVGet, 0, len(c.QueryParams()))
	for keyspace, keys := range c.QueryParams() {
		kvs = append(kvs, lo.Map(keys, func(item string, index int) types.KVGet {
			return types.KVGet{
				Keyspace: keyspace,
				Key:      item,
			}
		})...)
	}
	return kvs
}

func filterFromQuery(c *echo.Context) (*jqf.Filter, error) {
	const filterQueryParam = "filter"
	raw := c.QueryParam(filterQueryParam)
	if len(raw) == 0 {
		return nil, nil
	}

	filter, err := jqf.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("parsing filter: %w", err)
	}
	return filter, nil
}
