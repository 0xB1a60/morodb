package main

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/cmd/client/http/endpoints"
)

func TestSettings(t *testing.T) {
	t.Parallel()

	url := "/database/settings"

	res := newGetRequest(t, firstInstance, url)
	requireStatus(t, res, http.StatusOK)

	settings := bodyAsT[endpoints.ReadSettingsResult](t, res)
	require.True(t, settings.Compression)
	require.True(t, settings.BlockIndex)
	require.Nil(t, settings.NextCompression)
	require.Nil(t, settings.NextBlockIndex)

	res = newPatchRequest(t, secondInstance, url, toJson(t, endpoints.ChangeSettings{}))
	requireStatus(t, res, http.StatusBadRequest)

	res = newPatchRequest(t, secondInstance, url, toJson(t, endpoints.ChangeSettings{BlockIndex: new(true)}))
	requireStatus(t, res, http.StatusBadRequest)

	res = newPatchRequest(t, secondInstance, url, toJson(t, endpoints.ChangeSettings{Compression: new(true)}))
	requireStatus(t, res, http.StatusBadRequest)

	res = newPatchRequest(t, secondInstance, url, toJson(t, endpoints.ChangeSettings{Compression: new(false)}))
	requireStatus(t, res, http.StatusOK)

	res = newGetRequest(t, firstInstance, url)
	requireStatus(t, res, http.StatusOK)

	settings = bodyAsT[endpoints.ReadSettingsResult](t, res)
	require.True(t, settings.Compression)
	require.True(t, settings.BlockIndex)
	require.False(t, *settings.NextCompression)
	require.Nil(t, settings.NextBlockIndex)

	res = newPatchRequest(t, secondInstance, url, toJson(t, endpoints.ChangeSettings{BlockIndex: new(false)}))
	requireStatus(t, res, http.StatusOK)

	res = newGetRequest(t, firstInstance, url)
	requireStatus(t, res, http.StatusOK)

	settings = bodyAsT[endpoints.ReadSettingsResult](t, res)
	require.True(t, settings.Compression)
	require.True(t, settings.BlockIndex)
	require.False(t, *settings.NextCompression)
	require.False(t, *settings.NextBlockIndex)

}
