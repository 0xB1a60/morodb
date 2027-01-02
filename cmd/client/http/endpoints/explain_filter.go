package endpoints

import (
	"net/http"
	"strings"
	"time"

	"github.com/bytedance/sonic"
	"github.com/labstack/echo/v5"
	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

const filterPathParam = "filter"

type KVWithTrace struct {
	Keyspace string `json:"keyspace" validate:"required"`
	Key      string `json:"key" validate:"required"`

	Value sonic.NoCopyRawMessage `json:"value" swaggertype:"object" validate:"required"`

	Version uint64 `json:"version" validate:"required"`

	ExpiresAt *time.Time `json:"expires_at,omitempty" format:"date-time"`

	Trace Trace `json:"trace" validate:"required"`
}

// Trace is an almost 1-1 copy of jqf but with json tags
type Trace struct {
	Label string `json:"label" validate:"required"`

	Pass     bool     `json:"pass" validate:"required"`
	Props    []string `json:"props" validate:"required"`
	Children []Trace  `json:"children,omitempty"`
}

// explainFilterKey godoc
//
//	@Summary      Explain how a filter evaluates against a single key
//	@Description  Evaluates a jqf filter against one key in one keyspace and returns a trace
//	@Description  showing how the filter was applied to the stored document.
//	@Description  A filter that is too long for the URL can be sent in a JSON body, `{"filter": "..."}`, to `QUERY /kvs/explain/{keyspace}/{key}`.
//	@Description  By default the response is JSON. If X-PRETTY is true, the response is an
//	@Description  HTML rendering of the trace instead.
//	@Tags         kvs
//	@Produce      json
//	@Produce      html
//	@Param        filter              path    string  true   "jqf filter expression (URL-encoded)"
//	@Param        keyspace            path    string  true   "Keyspace containing the key"
//	@Param        key                 path    string  true   "Key to evaluate the filter against"
//	@Param        X-PRETTY            header  bool    false  "Set to true to render the trace as HTML instead of JSON"  default(false)
//	@Param        X-RE-VERIFY-LATEST  header  bool    false  "Re-check after reading that the result is the latest state, can be slow while there are many writes"  default(false)
//	@Success      200  {object}  KVWithTrace    "Trace of the filter evaluation (JSON), or text/html when X-PRETTY is true"
//	@Failure      400  {object}  ErrorResponse  "Invalid filter, invalid options or header, or user error"
//	@Failure      404  {object}  ErrorResponse  "Key not found"
//	@Failure      500  {object}  ErrorResponse  "Internal server error"
//	@Router       /kvs/explain/{filter}/{keyspace}/{key} [get]
func (e *Endpoints) explainFilterKey(c *echo.Context) error {
	filter, err := jqf.Parse(c.Param(filterPathParam))
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}
	return e.explainFilterOfKey(c, *filter)
}

// explainBodyFilterKey is explainFilterKey with the filter in the body of a QUERY request
func (e *Endpoints) explainBodyFilterKey(c *echo.Context) error {
	filter, ok, err := filterFromBody(c)
	if !ok {
		return err
	}
	return e.explainFilterOfKey(c, *filter)
}

func (e *Endpoints) explainFilterOfKey(c *echo.Context, filter jqf.Filter) error {
	return e.explainFilter(c, filter, []types.KVGet{
		{
			Key:      c.Param(keyPathParam),
			Keyspace: c.Param(keyspacePathParam),
		},
	}, true)
}

// explainFilterFromQueryParams godoc
//
//	@Summary      Explain how a filter evaluates against multiple keys
//	@Description  Evaluates a jqf filter against one or more keys across one or more keyspaces and returns a trace
//	@Description  for each, showing how the filter was applied to the stored document.
//	@Description  Each query parameter name is treated as a keyspace, and each value as a key in that keyspace.
//	@Description  A parameter can be repeated to select several keys in the same keyspace,
//	@Description  e.g. `?users=alice&users=bob&sessions=abc123`.
//	@Description  At least 1 and at most 10240 distinct keys can be requested.
//	@Description  A filter that is too long for the URL can be sent in a JSON body, `{"filter": "..."}`, to `QUERY /kvs/explain`.
//	@Description  By default the response is JSON. If X-PRETTY is true, the response is an
//	@Description  HTML rendering of the trace instead.
//	@Tags         kvs
//	@Produce      json
//	@Produce      html
//	@Param        filter              path    string    true   "jqf filter expression (URL-encoded)"
//	@Param        keyspace            query   []string  false  "Dynamic: the parameter NAME is the keyspace and each VALUE is a key (repeatable). Swagger UI cannot render arbitrary parameter names; use the Try it out URL directly."  collectionFormat(multi)
//	@Param        X-PRETTY            header  bool      false  "Set to true to render the traces as HTML instead of JSON"  default(false)
//	@Param        X-RE-VERIFY-LATEST  header  bool      false  "Re-check after reading that the result is the latest state, can be slow while there are many writes"  default(false)
//	@Success      200  {array}   KVWithTrace    "Trace of the filter evaluation for each key (JSON), or text/html when X-PRETTY is true"
//	@Failure      400  {object}  ErrorResponse  "Invalid filter, invalid options or header, or user error"
//	@Failure      500  {object}  ErrorResponse  "Internal server error"
//	@Router       /kvs/explain/{filter} [get]
func (e *Endpoints) explainFilterFromQueryParams(c *echo.Context) error {
	filter, err := jqf.Parse(c.Param(filterPathParam))
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}
	return e.explainFilter(c, *filter, kvsFromQuery(c), false)
}

// explainBodyFilterFromQueryParams is explainFilterFromQueryParams with the filter in the body of a QUERY request
func (e *Endpoints) explainBodyFilterFromQueryParams(c *echo.Context) error {
	filter, ok, err := filterFromBody(c)
	if !ok {
		return err
	}
	return e.explainFilter(c, *filter, kvsFromQuery(c), false)
}

// explainFilterMultiKeyspace godoc
//
//	@Summary      Explain how a filter evaluates against multiple keys (request body)
//	@Description  Evaluates a jqf filter against one or more keys across one or more keyspaces and returns a trace
//	@Description  for each, showing how the filter was applied to the stored document.
//	@Description  The keys to evaluate are provided as a JSON array in the request body, each item naming a keyspace and a key.
//	@Description  At least 1 and at most 10240 distinct keys can be requested.
//	@Description  By default the response is JSON. If X-PRETTY is true, the response is an
//	@Description  HTML rendering of the trace instead.
//	@Tags         kvs
//	@Accept       json
//	@Produce      json
//	@Produce      html
//	@Param        filter              path    string   true   "jqf filter expression (URL-encoded)"
//	@Param        body                body    []KVGet  true   "Keys to evaluate the filter against"
//	@Param        X-PRETTY            header  bool     false  "Set to true to render the traces as HTML instead of JSON"  default(false)
//	@Param        X-RE-VERIFY-LATEST  header  bool     false  "Re-check after reading that the result is the latest state, can be slow while there are many writes"  default(false)
//	@Success      200  {array}   KVWithTrace    "Trace of the filter evaluation for each key (JSON), or text/html when X-PRETTY is true"
//	@Failure      400  {object}  ErrorResponse  "Invalid request body, invalid filter, invalid options or header, or user error"
//	@Failure      413  {object}  map[string]string  "Request body over 1GB; the body is an object with a message field"
//	@Failure      500  {object}  ErrorResponse  "Internal server error"
//	@Router       /kvs/explain/{filter} [post]
func (e *Endpoints) explainFilterMultiKeyspace(c *echo.Context) error {
	var body []KVGet
	if err := c.Bind(&body); err != nil {
		return respondBodyError(c, err)
	}

	filter, err := jqf.Parse(c.Param(filterPathParam))
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}
	return e.explainFilter(c, *filter, toKVGets(body), false)
}

func (e *Endpoints) explainFilter(c *echo.Context, filter jqf.Filter, keys []types.KVGet, singleKey bool) error {
	opts, err := reVerifyLatestOption(c, morodb.WithExplainFilterReVerifyLatest())
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	const prettyHeader = "X-PRETTY"
	pretty, err := boolHeader(c, prettyHeader)
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	kvs, err := e.db.ExplainFilterKVs(c.Request().Context(), filter, keys, opts...)
	if err != nil {
		return respondError(c, err)
	}

	if singleKey && len(kvs) == 0 {
		return c.JSON(http.StatusNotFound, keyNotFoundBody)
	}

	traces := lo.SliceToMap(kvs, func(item types.TracedKV) (jqf.DocKey, jqf.Trace) {
		return jqf.DocKey{
			Keyspace: item.Keyspace,
			Key:      item.Key,
		}, item.Trace
	})

	if pretty {
		return c.HTML(http.StatusOK, jqf.RenderTracesHTML(traces))
	}

	if singleKey {
		return c.JSON(http.StatusOK, fromKVtoKVWithTrace(kvs)[0])
	}
	return c.JSON(http.StatusOK, fromKVtoKVWithTrace(kvs))
}

func fromKVtoKVWithTrace(values []types.TracedKV) []KVWithTrace {
	return lo.Map(values, func(item types.TracedKV, index int) KVWithTrace {
		return KVWithTrace{
			Keyspace:  item.Keyspace,
			Key:       item.Key,
			Value:     sonic.NoCopyRawMessage(item.Value),
			Version:   item.Version,
			ExpiresAt: item.ExpiresAt,
			Trace:     convertTrace(item.Trace),
		}
	})
}

func convertTrace(original jqf.Trace) Trace {
	return Trace{
		Label: original.Label,
		Pass:  original.Pass,
		Props: lo.Map(original.Props, func(item string, _ int) string {
			// a shown part of a value is not always valid UTF-8, which JSON requires
			return strings.ToValidUTF8(jqf.StripColors(item), "\uFFFD")
		}),
		Children: lo.Map(original.Children, func(item jqf.Trace, _ int) Trace {
			return convertTrace(item)
		}),
	}
}
