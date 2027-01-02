package http

import (
	"net/http"

	"github.com/bytedance/sonic"
	"github.com/labstack/echo/v5"
)

type SonicSerializer struct{}

func (j *SonicSerializer) Serialize(c *echo.Context, i any, _ string) error {
	b, err := sonic.Marshal(i)
	if err != nil {
		return err
	}
	_, err = c.Response().Write(b)
	return err
}

func (j *SonicSerializer) Deserialize(c *echo.Context, i any) error {
	return sonic.ConfigDefault.NewDecoder(c.Request().Body).Decode(i)
}

func defaultJSONContentType() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			r := c.Request()

			switch r.Method {
			case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, echo.QUERY:
				if r.Header.Get(echo.HeaderContentType) == "" {
					r.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
				}
			}

			return next(c)
		}
	}
}
