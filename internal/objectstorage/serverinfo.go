package objectstorage

import (
	"net/http"
	"strings"
)

func loadServerInfo(headers http.Header) ServerInfo {
	server := strings.ToLower(headers.Get("Server"))
	isMinioFamily := strings.Contains(server, "minio") ||
		strings.Contains(server, "silo")
	return ServerInfo{
		IsMinioFamily: isMinioFamily,
	}
}
