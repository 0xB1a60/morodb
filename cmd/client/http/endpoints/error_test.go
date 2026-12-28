package endpoints

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/pkg/morodb"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

func TestBodyTooLarge(t *testing.T) {
	t.Parallel()

	const limit = 100
	e := echo.New()
	e.Use(middleware.BodyLimit(limit))
	New(t.Context(), nil).Register(e)

	for _, target := range []struct{ method, path string }{
		{http.MethodPut, "/kvs/set/default/key"},
		{http.MethodPut, "/kvs/set"},
		{http.MethodPatch, "/kvs/patch/default/key"},
		{http.MethodPatch, "/kvs/patch"},
		{http.MethodPost, "/kvs/transact"},
		{http.MethodPost, "/kvs/get"},
		{http.MethodPost, "/kvs/exist"},
		{http.MethodPost, "/kvs/explain/a%20=%201"},
		{http.MethodPatch, "/database/settings"},
	} {
		t.Run(target.method+" "+target.path, func(t *testing.T) {
			t.Parallel()

			body := `[{"key":"` + strings.Repeat("a", limit) + `"}]`
			for name, reader := range map[string]io.Reader{
				"known size": strings.NewReader(body),
				// hides the size, as a chunked body does
				"unknown size": io.MultiReader(strings.NewReader(body)),
			} {
				req := httptest.NewRequestWithContext(t.Context(), target.method, target.path, reader)
				req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
				res := httptest.NewRecorder()
				e.ServeHTTP(res, req)
				require.Equal(t, http.StatusRequestEntityTooLarge, res.Code, name)
				require.JSONEq(t, `{"message":"Request Entity Too Large"}`, res.Body.String(), name)
			}
		})
	}
}

type failingDb struct {
	morodb.Database

	err error
}

func (d *failingDb) GetKVs(context.Context, []types.KVGet, ...morodb.GetOption) ([]types.KV, error) {
	return nil, d.err
}

func (d *failingDb) ExistKVs(context.Context, []types.KVGet, ...morodb.ExistOption) ([]types.KeyVersioned, error) {
	return nil, d.err
}

func TestRespondError(t *testing.T) {
	t.Parallel()

	canceled, cancel := context.WithCancel(t.Context())
	cancel()

	for name, tc := range map[string]struct {
		ctx    context.Context
		err    error
		status int
		logged bool
	}{
		"internal":       {ctx: t.Context(), err: fmt.Errorf("storage is down"), status: http.StatusInternalServerError, logged: true},
		"user":           {ctx: t.Context(), err: &morodb.Error{Kind: morodb.KindUser, Err: fmt.Errorf("bad key")}, status: http.StatusBadRequest},
		"closed":         {ctx: t.Context(), err: &morodb.Error{Kind: morodb.KindUser, Err: morodb.ErrClosed}, status: http.StatusServiceUnavailable},
		"client is gone": {ctx: canceled, err: context.Canceled, status: http.StatusInternalServerError},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			for _, target := range []struct{ method, path, route string }{
				{http.MethodGet, "/kvs/get/default/key", "/kvs/get/:keyspace/:key"},
				{http.MethodHead, "/kvs/exist/default/key", "/kvs/exist/:keyspace/:key"},
			} {
				var logs strings.Builder
				e := echo.New()
				e.Logger = slog.New(slog.NewTextHandler(&logs, nil))
				New(t.Context(), &failingDb{err: tc.err}).Register(e)

				res := httptest.NewRecorder()
				e.ServeHTTP(res, httptest.NewRequestWithContext(tc.ctx, target.method, target.path, nil))
				require.Equal(t, tc.status, res.Code)

				if !tc.logged {
					require.Empty(t, logs.String())
					continue
				}
				require.Contains(t, logs.String(), "path="+target.route)
				require.Contains(t, logs.String(), tc.err.Error())
			}
		})
	}
}
