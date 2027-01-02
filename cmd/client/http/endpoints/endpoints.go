package endpoints

import (
	"context"

	"github.com/labstack/echo/v5"

	"github.com/0xB1a60/morodb/pkg/morodb"
)

type Endpoints struct {
	db morodb.Database

	// closed on shutdown, used to end the watches that otherwise never do
	shutdownCh <-chan struct{}
}

func New(serverCtx context.Context, db morodb.Database) *Endpoints {
	return &Endpoints{
		db:         db,
		shutdownCh: serverCtx.Done(),
	}
}

func (e *Endpoints) Register(router *echo.Echo) {
	// not with a group, which would answer a wrong method with the status 404 instead of 405
	router.Use(rejectInvalidQuery)

	// keyspaces
	router.GET("/keyspaces", e.listKeyspaces)

	// kvs

	// exist
	router.HEAD("/kvs/exist/:keyspace/:key", e.existKey)
	router.GET("/kvs/exist", e.existFromQueryParams)
	router.POST("/kvs/exist", e.existMultiKeyspace)

	// get
	router.GET("/kvs/get/:keyspace/:key", e.getKey)
	router.GET("/kvs/get", e.getFromQueryParams)
	router.POST("/kvs/get", e.getMultiKeyspace)

	// list
	router.GET("/kvs/list/:keyspace", e.listKVs)
	router.QUERY("/kvs/list/:keyspace", e.listKVs)

	// watch
	router.GET("/kvs/watch/:keyspace/:key", e.watchKey)
	router.GET("/kvs/watch/:keyspace", e.watchKeyspace)
	router.QUERY("/kvs/watch/:keyspace", e.watchKeyspace)
	router.GET("/kvs/watch", e.watchFromQueryParams)

	// set
	router.POST("/kvs/set/:keyspace/:key", e.setKey)
	router.PUT("/kvs/set/:keyspace/:key", e.setKey)
	router.POST("/kvs/set", e.setFromBody)
	router.PUT("/kvs/set", e.setFromBody)

	// patch
	router.PATCH("/kvs/patch/:keyspace/:key", e.patchKey)
	router.PATCH("/kvs/patch", e.patchFromBody)

	// transact
	router.POST("/kvs/transact", e.transact)
	router.PUT("/kvs/transact", e.transact)

	// explain
	router.GET("/kvs/explain/:filter/:keyspace/:key", e.explainFilterKey)
	router.GET("/kvs/explain/:filter", e.explainFilterFromQueryParams)
	router.POST("/kvs/explain/:filter", e.explainFilterMultiKeyspace)
	router.QUERY("/kvs/explain/:keyspace/:key", e.explainBodyFilterKey)
	router.QUERY("/kvs/explain", e.explainBodyFilterFromQueryParams)

	// snapshot freeze
	router.DELETE("/snapshot/:id", e.removeSnapshotFreeze)

	// settings
	router.GET("/database/settings", e.readSettings)
	router.PATCH("/database/settings", e.changeSettings)
}

var keyNotFoundBody = ErrorResponse{
	Error: "key not found",
}

type ErrorResponse struct {
	Error string `json:"error" validate:"required"`
}

func errorBody(err error) ErrorResponse {
	return ErrorResponse{
		Error: err.Error(),
	}
}
