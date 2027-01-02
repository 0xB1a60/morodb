package json

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/writemarker"
)

type PatchType int

const (
	// PatchSet replaces the value, and creates it when it is missing
	PatchSet PatchType = iota
	// PatchRemove does nothing when the value is missing
	PatchRemove
	// PatchIncrement adds to a number, and creates it when it is missing
	PatchIncrement
	// patchWrapVector puts a vector marker around an array, which must exist
	patchWrapVector
)

type PatchOp struct {
	Type PatchType
	// Path has at least one segment and no fan-out, the first one is a field name
	Path []jqf.PathSegment
	// Value is any valid JSON value, for PatchIncrement one accepted by ValidateAmount. Not used by PatchRemove
	Value []byte
}

// PatchError is an operation that does not fit the document
type PatchError struct {
	// Op is the position of the operation
	Op  int
	Err error
}

func (e *PatchError) Error() string {
	return fmt.Sprintf("operation %d: %s", e.Op, e.Err)
}

func (e *PatchError) Unwrap() error {
	return e.Err
}

var (
	errRepeatedName   = fmt.Errorf("the field name in the path is not unique in its object")
	errMissingElement = fmt.Errorf("the array element in the path does not exist, only one at the end of the path can be added")
	errBeyondEnd      = fmt.Errorf("the index is beyond the end of the array")
	errParentType     = fmt.Errorf("a parent in the path has another type")
	errNotNumber      = fmt.Errorf("the current value is not a number")
	errNotInt64       = fmt.Errorf("the current whole number is outside the int64 range")
	errOverflow       = fmt.Errorf("the result is outside the int64 range")
	errPartOfVector   = fmt.Errorf("a part of a vector cannot be changed, only all of it")
	errNotArray       = fmt.Errorf("the value is not an array")
	errInfinite       = fmt.Errorf("the result is too large for a float64")
)

// ApplyPatch returns a new document with the operations applied in order to doc, which has to be a valid object and is
// not changed. Everything that no operation changes keeps its text and its place. Fails with a PatchError
func ApplyPatch(doc []byte, ops []PatchOp) ([]byte, error) {
	names := make(map[string]struct{})
	size := len(doc)
	for _, op := range ops {
		size += len(op.Value)
		for _, segment := range op.Path {
			// quotes, colon, comma and brackets
			size += len(segment.Key) + 8
			if segment.Index == nil {
				names[segment.Key] = struct{}{}
			}
		}
	}

	root := &patchNode{src: primitive.BytesToString(doc)}
	for i, op := range ops {
		if err := root.apply(op, names); err != nil {
			return nil, &PatchError{Op: i, Err: err}
		}
	}
	return root.write(make([]byte, 0, size)), nil
}

// patchNode is a value of the document. It is only read in detail when the first operation goes into it, and only once
type patchNode struct {
	// src is the text of the value, without spaces around it
	src string

	// name is the text before the value of an added field, the others have it in src of the parent
	name string

	// isChanged is false when src is still the value
	isChanged bool

	// the rest is set when the value is an object or an array that was opened
	isOpened bool
	items    []patchItem
	// fields are the positions in items of the names that the patch uses, repeatedField when there is more than one
	fields map[string]int
}

const repeatedField = -1

// patchItem is kept small, as a large array has many of them
type patchItem struct {
	// positions in src of the parent: the text between two commas, and the value inside it
	start, valueStart, valueEnd, end uint32

	// value is nil when no operation went into it
	value *patchNode

	isAdded   bool
	isRemoved bool
}

func (n *patchNode) apply(op PatchOp, names map[string]struct{}) error {
	current := n
	parents := make([]*patchNode, 0, len(op.Path))
	changed := func() {
		for _, parent := range parents {
			parent.isChanged = true
		}
	}

	for depth, segment := range op.Path {
		isLast := depth == len(op.Path)-1

		// the document itself is never a vector
		if depth != 0 && current.isVector() {
			return errPartOfVector
		}

		if !current.fits(segment) {
			switch op.Type {
			case PatchRemove:
				return nil
			case PatchIncrement:
				return errParentType
			case patchWrapVector:
				return errNotArray
			case PatchSet:
			}

			// replaced as if it was missing
			created, err := createParents(op.Path[depth:], op.Value)
			if err != nil {
				return err
			}
			current.replace(created)
			changed()
			return nil
		}

		current.open(names)
		parents = append(parents, current)

		position, exist, err := current.find(segment)
		if err != nil {
			return err
		}

		if !exist {
			switch op.Type {
			case PatchRemove:
				return nil
			case patchWrapVector:
				return errNotArray
			case PatchSet, PatchIncrement:
			}

			if segment.Index != nil {
				if !isLast {
					return errMissingElement
				}
				if *segment.Index != len(current.items) {
					return errBeyondEnd
				}
			}

			created, err := createParents(op.Path[depth+1:], op.Value)
			if err != nil {
				return err
			}
			current.add(segment, created)
			changed()
			return nil
		}

		if isLast && op.Type == PatchRemove {
			current.remove(segment, position)
			changed()
			return nil
		}

		item := &current.items[position]
		if item.value == nil {
			item.value = &patchNode{src: current.src[item.valueStart:item.valueEnd]}
		}
		current = item.value
	}

	value := trimSpace(op.Value)
	switch op.Type {
	case PatchIncrement:
		sum, err := increment(current.src, value)
		if err != nil {
			return err
		}
		value = sum
	case patchWrapVector:
		if current.src[0] != '[' {
			return errNotArray
		}
		value = vectorMarkerStart + current.src + "}"
	case PatchSet, PatchRemove:
	}
	current.replace(value)
	changed()
	return nil
}

const vectorMarkerStart = `{"` + writemarker.InternalMarkerField + `":true,"` + writemarker.TypeField + `":"` +
	writemarker.VectorType + `","` + writemarker.ValueField + `":`

// isVector reports whether the value is a vector marker. Nothing can go into one, so its src is never outdated
func (n *patchNode) isVector() bool {
	if n.isOpened || n.src[0] != '{' || !strings.Contains(n.src, writemarker.InternalMarkerField) {
		return false
	}
	return isVectorMarker(gjson.Parse(n.src))
}

func (n *patchNode) replace(value string) {
	*n = patchNode{src: value, name: n.name}
}

// fits reports whether the value can have the segment: a name needs an object, and an index an array
func (n *patchNode) fits(segment jqf.PathSegment) bool {
	if segment.Index != nil {
		return n.src[0] == '['
	}
	return n.src[0] == '{'
}

func (n *patchNode) open(names map[string]struct{}) {
	if n.isOpened {
		return
	}
	n.isOpened = true
	n.fields = make(map[string]int)

	isObject := n.src[0] == '{'
	next := uint32(1)
	gjson.Parse(n.src).ForEach(func(k, v gjson.Result) bool {
		item := patchItem{
			start:      next,
			valueStart: uint32(v.Index),
			valueEnd:   uint32(v.Index + len(v.Raw)),
		}
		item.end = item.valueEnd
		for isSpace(n.src[item.end]) {
			item.end++
		}
		// the comma, or the end of the object or array
		next = item.end + 1

		if isObject {
			name := k.String()
			if _, ok := names[name]; ok {
				if _, isRepeated := n.fields[name]; isRepeated {
					n.fields[name] = repeatedField
				} else {
					n.fields[name] = len(n.items)
				}
			}
		}
		n.items = append(n.items, item)
		return true
	})
}

func (n *patchNode) find(segment jqf.PathSegment) (int, bool, error) {
	if segment.Index != nil {
		return *segment.Index, *segment.Index < len(n.items), nil
	}

	position, ok := n.fields[segment.Key]
	if position == repeatedField {
		return 0, false, errRepeatedName
	}
	return position, ok, nil
}

func (n *patchNode) add(segment jqf.PathSegment, value string) {
	item := patchItem{
		value:   &patchNode{src: value},
		isAdded: true,
	}
	if segment.Index == nil {
		item.value.name = quote(segment.Key) + ":"
		n.fields[segment.Key] = len(n.items)
	}
	n.items = append(n.items, item)
}

func (n *patchNode) remove(segment jqf.PathSegment, position int) {
	if segment.Index != nil {
		n.items = slices.Delete(n.items, position, position+1)
		return
	}
	// kept, as the positions in fields would change
	n.items[position].isRemoved = true
	delete(n.fields, segment.Key)
}

func (n *patchNode) write(result []byte) []byte {
	if !n.isChanged {
		return append(result, n.src...)
	}

	result = append(result, n.src[0])
	isFirst := true
	for _, item := range n.items {
		if item.isRemoved {
			continue
		}
		if !isFirst {
			result = append(result, ',')
		}
		isFirst = false

		switch {
		case item.isAdded:
			result = append(result, item.value.name...)
			result = item.value.write(result)
		case item.value == nil:
			result = append(result, n.src[item.start:item.end]...)
		default:
			result = append(result, n.src[item.start:item.valueStart]...)
			result = item.value.write(result)
			result = append(result, n.src[item.valueEnd:item.end]...)
		}
	}

	if n.src[0] == '[' {
		return append(result, ']')
	}
	return append(result, '}')
}

// createParents returns the value inside new objects for the names in the path. An index is only possible at the end
// and as 0, as the array is new
func createParents(path []jqf.PathSegment, value []byte) (string, error) {
	var sb strings.Builder
	for i, segment := range path {
		if segment.Index == nil {
			sb.WriteByte('{')
			sb.WriteString(quote(segment.Key))
			sb.WriteByte(':')
			continue
		}

		if i != len(path)-1 {
			return "", errMissingElement
		}
		if *segment.Index != 0 {
			return "", errBeyondEnd
		}
		sb.WriteByte('[')
	}

	sb.WriteString(trimSpace(value))
	for _, segment := range slices.Backward(path) {
		if segment.Index == nil {
			sb.WriteByte('}')
		} else {
			sb.WriteByte(']')
		}
	}
	return sb.String(), nil
}

// quote returns the field name as a JSON string, only with the escapes that are required
func quote(name string) string {
	const hex = "0123456789abcdef"

	result := make([]byte, 0, len(name)+2)
	result = append(result, '"')
	for i := range len(name) {
		switch c := name[i]; {
		case c == '"' || c == '\\':
			result = append(result, '\\', c)
		case c < ' ':
			result = append(result, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xf])
		default:
			result = append(result, c)
		}
	}
	return string(append(result, '"'))
}

// trimSpace returns the text of a valid JSON value without the spaces around it
func trimSpace(val []byte) string {
	return strings.Trim(primitive.BytesToString(val), " \t\r\n")
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

// ValidateAmount checks that a valid JSON value can be added to a number
func ValidateAmount(val []byte) error {
	amount := trimSpace(val)
	if !isNumber(amount) {
		return fmt.Errorf("must be a number")
	}

	if isWhole(amount) {
		if _, err := strconv.ParseInt(amount, 10, 64); err != nil {
			return fmt.Errorf("a whole number must be in the int64 range")
		}
		return nil
	}

	if _, err := strconv.ParseFloat(amount, 64); err != nil {
		return fmt.Errorf("the number is too large")
	}
	return nil
}

// increment adds two numbers: exactly when both are whole, otherwise as float64
func increment(current, amount string) (string, error) {
	if !isNumber(current) {
		return "", errNotNumber
	}

	if isWhole(current) {
		a, err := strconv.ParseInt(current, 10, 64)
		if err != nil {
			return "", errNotInt64
		}

		if isWhole(amount) {
			b, err := strconv.ParseInt(amount, 10, 64)
			if err != nil {
				return "", fmt.Errorf("parsing amount: %w", err)
			}

			sum := a + b
			if (sum > a) != (b > 0) {
				return "", errOverflow
			}
			return strconv.FormatInt(sum, 10), nil
		}
	}

	// a number that is too large is parsed as infinite, which the sum then is as well
	a, _ := strconv.ParseFloat(current, 64)
	b, _ := strconv.ParseFloat(amount, 64)
	sum := a + b
	if math.IsInf(sum, 0) || math.IsNaN(sum) {
		return "", errInfinite
	}

	// a large one has an exponent, as without it the next increment would read it as a whole number outside the
	// int64 range
	format := byte('f')
	if abs := math.Abs(sum); abs != 0 && (abs < 1e-6 || abs >= 1e18) {
		format = 'e'
	}
	return strconv.FormatFloat(sum, format, -1, 64), nil
}

func isNumber(val string) bool {
	return val[0] == '-' || (val[0] >= '0' && val[0] <= '9')
}

// isWhole decides by the text of the number: 1.0 and 1e2 are not whole
func isWhole(number string) bool {
	return !strings.ContainsAny(number, ".eE")
}
