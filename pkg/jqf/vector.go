package jqf

import (
	"bytes"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/0xB1a60/morodb/internal/vector"
)

// The metrics of a vector condition, which are its [Condition.Operator]. They are not reserved, as they are a metric
// only after a path.
const (
	MetricCosine    = "cosine"
	MetricEuclidean = "euclidean"
)

func isMetric(op string) bool {
	return op == MetricCosine || op == MetricEuclidean
}

// maxDistance returns the largest distance of a metric.
func maxDistance(metric string) float64 {
	if metric == MetricCosine {
		return 2
	}
	return math.Inf(1)
}

// VectorLimit is a limit of a distance, Operator is one of <, <=, > and >=.
type VectorLimit struct {
	Operator string
	Distance float64
}

func (l VectorLimit) isUpper() bool {
	return l.Operator == "<" || l.Operator == "<="
}

func (l VectorLimit) holds(distance float64) bool {
	switch l.Operator {
	case "<":
		return distance < l.Distance
	case "<=":
		return distance <= l.Distance
	case ">":
		return distance > l.Distance
	}
	return distance >= l.Distance
}

// String renders the limit as it is written in a filter.
func (l VectorLimit) String() string {
	return l.Operator + " " + formatValue(l.Distance)
}

// VectorValue is the parsed form of what comes after the metric of a vector condition, e.g. (< 0.3) [0.12, -0.5].
type VectorValue struct {
	// Limits has one limit, or a lower and then an upper one.
	Limits []VectorLimit
	// Query is the query vector.
	Query []float32

	// encoded is the query vector as the vectors of documents are stored
	encoded []byte
}

func (v VectorValue) holds(distance float64) bool {
	for _, limit := range v.Limits {
		if !limit.holds(distance) {
			return false
		}
	}
	return true
}

func (v VectorValue) limitsString(separator string) string {
	parts := make([]string, len(v.Limits))
	for i, limit := range v.Limits {
		parts[i] = limit.String()
	}
	return strings.Join(parts, separator)
}

// String renders the limits and the query vector, of which a long one is cut, as it has hundreds of numbers.
func (v VectorValue) String() string {
	const maxShown, shownOfMore = 8, 3

	shown := v.Query
	if len(shown) > maxShown {
		shown = shown[:shownOfMore]
	}
	query := strings.TrimSuffix(FormatVector(shown), "]")
	if more := len(v.Query) - len(shown); more > 0 {
		query += fmt.Sprintf(", … %d more", more)
	}
	return fmt.Sprintf("(%s) %s]", v.limitsString(", "), query)
}

// FormatVector returns the text that a query vector has in a filter.
func FormatVector(numbers []float32) string {
	text := []byte{'['}
	for i, number := range numbers {
		if i != 0 {
			text = append(text, ", "...)
		}
		text = strconv.AppendFloat(text, float64(number), 'g', -1, 32)
	}
	return string(append(text, ']'))
}

// Vectors has the vectors of the document that a filter is applied to.
type Vectors interface {
	// Distance compares the vector at the path with the query, it returns false when the document has no vector there.
	// The path has the field names as they are written in a filter, with quotes only where a name needs them. The query
	// has its numbers as little-endian float32.
	Distance(path, metric string, query []byte) (VectorDistance, bool)
}

// VectorDistance is how a vector of a document compares to a query vector.
type VectorDistance struct {
	// Dimensions is how many numbers the vector of the document has.
	Dimensions int
	// OnlyZeros is set when the vector has no direction, so there is no cosine distance.
	OnlyZeros bool
	// Distance is NaN when there is none, which is also when the dimensions are different.
	Distance float64
}

// VectorCondition is a condition on a vector, for callers that find the vectors within its limits on their own. A
// vector is only within them when it has as many numbers as the query.
type VectorCondition struct {
	// Path is as in [Vectors].
	Path   string
	Metric string
	Limits []VectorLimit
	// Query has the numbers as little-endian float32, it must not be changed.
	Query []byte
}

func toVectorCondition(c Condition) (VectorCondition, bool) {
	value, ok := c.Value.(VectorValue)
	if !ok {
		return VectorCondition{}, false
	}
	return VectorCondition{Path: vectorPath(c.Path), Metric: c.Operator, Limits: value.Limits, Query: value.encoded}, true
}

// vectorPath returns the text of a path that has only field names, which the parser makes sure of.
func vectorPath(path []PathSegment) string {
	names := make([]string, len(path))
	for i, seg := range path {
		names[i] = seg.Key
	}
	return vector.FormatPath(names)
}

// VectorConditions returns every condition of the filter that is on a vector.
func (cf *CompiledFilter) VectorConditions() []VectorCondition {
	var conditions []VectorCondition
	for _, c := range collectAll(cf.filter.Root) {
		if condition, ok := toVectorCondition(c); ok {
			conditions = append(conditions, condition)
		}
	}
	return conditions
}

// RequiredVectors returns conditions of which every matching document fulfills at least one, or nothing when a document
// can match without a vector.
func (cf *CompiledFilter) RequiredVectors() []VectorCondition {
	return requiredVectors(cf.filter.Root)
}

func requiredVectors(g Group) []VectorCondition {
	children := make([][]VectorCondition, 0, len(g.Conditions)+len(g.Groups))
	for _, c := range g.Conditions {
		var required []VectorCondition
		if condition, ok := toVectorCondition(c); ok {
			required = []VectorCondition{condition}
		}
		children = append(children, required)
	}
	for _, sub := range g.Groups {
		children = append(children, requiredVectors(sub))
	}

	if g.Logic == "OR" {
		if slices.ContainsFunc(children, func(child []VectorCondition) bool { return len(child) == 0 }) {
			return nil
		}
		return slices.Concat(children...)
	}

	// any of them is enough, the one with the fewest conditions is the least work
	var fewest []VectorCondition
	for _, child := range children {
		if len(child) != 0 && (fewest == nil || len(child) < len(fewest)) {
			fewest = child
		}
	}
	return fewest
}

// --- Parsing -----------------------------------------------------------

// parseVector parses what comes after the path of a vector condition:
//
//	metric "(" limit [ "," limit ] ")" "[" NUMBER { "," NUMBER } "]"
func (p *parser) parseVector(path []PathSegment, pathPos int) (Condition, error) {
	metric := p.advance()

	if slices.ContainsFunc(path, func(seg PathSegment) bool { return seg.FanOut || seg.Index != nil }) {
		return Condition{}, p.errAt(pathPos, "%q is inside an array, where a vector never is", pathSegmentsToString(path))
	}

	limits, err := p.parseVectorLimits(metric)
	if err != nil {
		return Condition{}, err
	}

	queryPos := p.peek().pos
	query, err := p.parseQueryVector(metric.val)
	if err != nil {
		return Condition{}, err
	}

	encoded := vector.Encode(query)
	if metric.val == MetricCosine && vector.HasOnlyZeros(encoded) {
		return Condition{}, p.errAt(queryPos, "the query vector has only zeros, so it has no direction that cosine could compare")
	}
	return Condition{Path: path, Operator: metric.val, Value: VectorValue{Limits: limits, Query: query, encoded: encoded}}, nil
}

func (p *parser) parseVectorLimits(metric token) ([]VectorLimit, error) {
	if t := p.peek(); t.typ != tokenLParen {
		return nil, p.errAt(t.pos, "%s needs a limit before the query vector, like %s(< 0.3), but found %s",
			metric.val, metric.val, describeToken(t))
	}
	p.advance()
	if t := p.peek(); t.typ == tokenRParen {
		return nil, p.errAt(t.pos, "the limit of %s is empty, it should be like %s(< 0.3)", metric.val, metric.val)
	}

	var limits []VectorLimit
	for {
		limit, err := p.parseVectorLimit(metric.val, limits)
		if err != nil {
			return nil, err
		}
		limits = append(limits, limit)

		if p.peek().typ != tokenComma {
			break
		}
		p.advance()
	}
	if _, err := p.expect(tokenRParen); err != nil {
		return nil, err
	}

	if len(limits) == 2 {
		if limits[0].isUpper() {
			limits[0], limits[1] = limits[1], limits[0]
		}
		lower, upper := limits[0], limits[1]
		if lower.Distance > upper.Distance || (lower.Distance == upper.Distance && (lower.Operator == ">" || upper.Operator == "<")) {
			return nil, p.errAt(metric.pos, "no distance is both %s and %s", lower, upper)
		}
	}
	return limits, nil
}

// parseVectorLimit parses the limit after the previous ones.
func (p *parser) parseVectorLimit(metric string, previous []VectorLimit) (VectorLimit, error) {
	op := p.peek()
	switch op.typ {
	case tokenLt, tokenLte, tokenGt, tokenGte:
	case tokenEq, tokenNeq:
		return VectorLimit{}, p.errAt(op.pos, "%s can't be used for a distance, as one is almost never exactly equal — use <, <=, > or >=", op.val)
	default:
		return VectorLimit{}, p.errAt(op.pos, "expected <, <=, > or >= here, like %s(< 0.3), but found %s", metric, describeToken(op))
	}
	p.advance()

	num := p.peek()
	if num.typ != tokenNumber {
		return VectorLimit{}, p.errAt(num.pos, "expected a number after %s, but found %s", op.val, describeToken(num))
	}
	p.advance()
	distance, err := strconv.ParseFloat(num.val, 64)
	if err != nil {
		return VectorLimit{}, p.errAt(num.pos, "%q doesn't look like a valid number", num.val)
	}

	limit := VectorLimit{Operator: op.val, Distance: distance}
	for _, other := range previous {
		if other.isUpper() == limit.isUpper() {
			kind := "lower"
			if limit.isUpper() {
				kind = "upper"
			}
			return VectorLimit{}, p.errAt(op.pos, "there are two %s limits, %s and %s — keep one", kind, other, limit)
		}
	}

	lowest, highest := 0.0, maxDistance(metric)
	var never, always bool
	switch limit.Operator {
	case "<":
		never, always = distance <= lowest, distance > highest
	case "<=":
		never, always = distance < lowest, distance >= highest
	case ">":
		never, always = distance >= highest, distance < lowest
	case ">=":
		never, always = distance > highest, distance <= lowest
	}
	between := "0 or more"
	if metric == MetricCosine {
		between = "between 0 and 2"
	}
	if never {
		return VectorLimit{}, p.errAt(op.pos, "%s can never match, as a %s distance is %s", limit, metric, between)
	}
	if always {
		return VectorLimit{}, p.errAt(op.pos, "%s always matches, as a %s distance is %s", limit, metric, between)
	}
	return limit, nil
}

func (p *parser) parseQueryVector(metric string) ([]float32, error) {
	start := p.peek()
	if start.typ == tokenFanOut {
		return nil, p.errAt(start.pos, "the query vector is empty, it needs at least one number")
	}
	if start.typ != tokenLBracket {
		return nil, p.errAt(start.pos, "%s needs a query vector after its limit, like [0.12, -0.5, 0.33], but found %s", metric, describeToken(start))
	}
	p.advance()

	var query []float32
	for {
		t := p.peek()
		if t.typ != tokenNumber {
			return nil, p.errAt(t.pos, "expected a number of the query vector here, but found %s", describeToken(t))
		}
		if len(query) == vector.MaxDimensions {
			return nil, p.errAt(t.pos, "the query vector has more than %d numbers", vector.MaxDimensions)
		}
		p.advance()

		number, err := vector.Parse(t.val)
		if err != nil {
			return nil, p.errAt(t.pos, "%s", err.Error())
		}
		if number == 0 {
			// -0 is the same number, so two query vectors that differ in it are the same too
			number = 0
		}
		query = append(query, number)

		switch t := p.peek(); t.typ {
		case tokenComma:
			p.advance()
		case tokenRBracket:
			p.advance()
			return query, nil
		default:
			return nil, p.errAt(t.pos, "expected \",\" or \"]\" after a number of the query vector, but found %s", describeToken(t))
		}
	}
}

// --- Evaluation --------------------------------------------------------

// compileVector compiles a vector condition. It reads the vector from the context, and not from the document, where a
// vector is an array like any other.
func compileVector(c Condition, value VectorValue) matcher {
	path := vectorPath(c.Path)
	return func(_ gjson.Result, ctx EvalContext) bool {
		if ctx.Vectors == nil {
			return false
		}
		actual, ok := ctx.Vectors.Distance(path, c.Operator, value.encoded)
		return ok && value.matches(actual)
	}
}

func (v VectorValue) matches(actual VectorDistance) bool {
	return actual.Dimensions == len(v.Query) && !math.IsNaN(actual.Distance) && v.holds(actual.Distance)
}

// explainVector mirrors compileVector. A match has the distance too, which helps to find a good limit.
func explainVector(c Condition, value VectorValue, root gjson.Result, ctx EvalContext) (bool, Trace) {
	var pass bool
	var actual string

	var distance VectorDistance
	var isVector bool
	if ctx.Vectors != nil {
		distance, isVector = ctx.Vectors.Distance(vectorPath(c.Path), c.Operator, value.encoded)
	}
	switch {
	case !isVector:
		val := resolveLinearPath(c.Path, root)
		actual = describeActual(val)
		if val.IsArray() {
			actual = "not a vector, it was written without the marker"
		}
	case distance.Dimensions != len(value.Query):
		actual = fmt.Sprintf("a vector of %d numbers, the query has %d", distance.Dimensions, len(value.Query))
	case c.Operator == MetricCosine && distance.OnlyZeros:
		actual = "a vector of only zeros, which has no direction"
	case math.IsNaN(distance.Distance):
		actual = "a vector with numbers that are too large or too small to compare"
	default:
		pass = value.holds(distance.Distance)
		actual = value.formatDistance(distance.Distance)
	}

	trace := Trace{Label: "Filter: " + c.String(), Pass: pass, Props: []string{statusLabel(pass)}}
	if !pass {
		trace.Props = append(trace.Props, "Expected: "+c.Operator+" "+value.limitsString(" and "))
	}
	trace.Props = append(trace.Props, "Actual: "+escapeColors(actual))
	return pass, trace
}

// formatDistance rounds a distance to 6 digits, unless it is then on the other side of a limit.
func (v VectorValue) formatDistance(distance float64) string {
	short := strconv.FormatFloat(distance, 'g', 6, 64)
	if rounded, err := strconv.ParseFloat(short, 64); err != nil || v.holds(rounded) != v.holds(distance) {
		return formatValue(distance)
	}
	return short
}

// --- Validation --------------------------------------------------------

// checkVectorLengths detects two vector conditions whose query vectors have different lengths, as a vector has only one.
func checkVectorLengths(conds []Condition) error {
	length := 0
	for _, c := range conds {
		value, ok := c.Value.(VectorValue)
		if !ok {
			continue
		}
		if length != 0 && length != len(value.Query) {
			return fmt.Errorf("contradiction: %q is compared with query vectors of %d and of %d numbers, but a vector has only one length",
				pathSegmentsToString(c.Path), length, len(value.Query))
		}
		length = len(value.Query)
	}
	return nil
}

// vectorsSatisfiable reports whether some array fulfills every vector condition of one path. Nothing is concluded from
// two metrics or two query vectors, so it only errs towards true.
func vectorsSatisfiable(lits []lit) bool {
	type distances struct {
		metric string
		query  []byte
		spans  []span[float64]
	}
	var groups []distances
	valueOf := func(l lit) VectorValue {
		value, _ := l.cond.Value.(VectorValue)
		return value
	}

	dimensions := 0
	for _, l := range lits {
		if l.neg {
			continue
		}
		if dimensions != 0 && dimensions != len(valueOf(l).Query) {
			return false
		}
		dimensions = len(valueOf(l).Query)
	}
	if dimensions == 0 {
		// an array that is not a vector
		return true
	}

	for _, l := range lits {
		value := valueOf(l)
		if len(value.Query) != dimensions {
			// it is only negated here, which the length already fulfills
			continue
		}
		i := slices.IndexFunc(groups, func(g distances) bool {
			return g.metric == l.cond.Operator && bytes.Equal(g.query, value.encoded)
		})
		if i == -1 {
			i = len(groups)
			groups = append(groups, distances{
				metric: l.cond.Operator,
				query:  value.encoded,
				spans:  numbers.between(0, maxDistance(l.cond.Operator)),
			})
		}

		within := numbers.all()
		for _, limit := range value.Limits {
			within = numbers.intersect(within, comparisonSpans(limit.Operator, limit.Distance))
		}
		if l.neg {
			within = numbers.complement(within)
		}
		groups[i].spans = numbers.intersect(groups[i].spans, within)
		if len(groups[i].spans) == 0 {
			return false
		}
	}
	return true
}
