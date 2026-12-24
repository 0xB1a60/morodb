package morodb

import (
	"errors"
	"fmt"
)

type ErrKind int

const (
	KindUser ErrKind = iota
	KindRetriesExhausted
	KindPreconditionFailed
)

type Error struct {
	Kind ErrKind
	Err  error
}

func (e Error) Error() string {
	return e.Err.Error()
}

func (e Error) Unwrap() error {
	return e.Err
}

func (e Error) IsUser() bool {
	return e.Kind == KindUser
}

func (e Error) IsRetriesExhausted() bool {
	return e.Kind == KindRetriesExhausted
}

func (e Error) IsPreconditionFailed() bool {
	return e.Kind == KindPreconditionFailed
}

func isUserErr(err error) bool {
	dbErr, ok := errors.AsType[*Error](err)
	return ok && dbErr.IsUser()
}

func userErrFmt(format string, a ...any) error {
	return &Error{Kind: KindUser, Err: fmt.Errorf(format, a...)}
}

func userErr(err error) error {
	return &Error{Kind: KindUser, Err: err}
}

func retriesExhaustedErr() error {
	return &Error{Kind: KindRetriesExhausted, Err: fmt.Errorf("retries exhausted")}
}
