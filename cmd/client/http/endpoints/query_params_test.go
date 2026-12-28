package endpoints

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/require"
)

func TestInvalidQuery(t *testing.T) {
	t.Parallel()

	e := echo.New()
	// a request that reaches the database panics
	New(t.Context(), nil).Register(e)

	for _, target := range []struct{ method, path string }{
		{http.MethodPut, "/kvs/set/default/key?expect-version=1%"},
		{http.MethodPut, "/kvs/set/default/key?delete=false;expect-version=1"},
		{http.MethodPatch, "/kvs/patch/default/key?expect-precondition=a%20=%zz"},
		{http.MethodGet, "/kvs/watch?default=100%"},
		{http.MethodGet, "/kvs/get?default=100%"},
		{http.MethodGet, "/kvs/list/default?filter=a%"},
	} {
		t.Run(target.method+" "+target.path, func(t *testing.T) {
			t.Parallel()

			res := httptest.NewRecorder()
			e.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), target.method, target.path, nil))
			require.Equal(t, http.StatusBadRequest, res.Code)
			require.Contains(t, res.Body.String(), "parsing query: ")
		})
	}
}

func TestWrongMethod(t *testing.T) {
	t.Parallel()

	e := echo.New()
	New(t.Context(), nil).Register(e)

	res := httptest.NewRecorder()
	e.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/kvs/get/default/key", nil))
	require.Equal(t, http.StatusMethodNotAllowed, res.Code)
}

func TestEmptyWriteParams(t *testing.T) {
	t.Parallel()

	e := echo.New()
	// a request that reaches the database panics
	New(t.Context(), nil).Register(e)

	for _, target := range []struct{ method, path, message string }{
		{http.MethodPut, "/kvs/set/default/key?expect-version=", "expect-version must not be empty"},
		{http.MethodPut, "/kvs/set/default/key?expires-at=", "expires-at must not be empty"},
		{http.MethodPatch, "/kvs/patch/default/key?expect-version", "expect-version must not be empty"},
	} {
		t.Run(target.method+" "+target.path, func(t *testing.T) {
			t.Parallel()

			res := httptest.NewRecorder()
			e.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), target.method, target.path, nil))
			require.Equal(t, http.StatusBadRequest, res.Code)
			require.Contains(t, res.Body.String(), target.message)
		})
	}
}
