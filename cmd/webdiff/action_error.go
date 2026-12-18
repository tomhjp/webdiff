package main

import (
	"errors"
	"fmt"
	"net/http"

	"connectrpc.com/connect"
)

// actionError is the error of an action on a checkout (worktree create,
// remove, rename) with the HTTP status of the agent API. The sandbox
// service makes the status into a Connect code (connectError).
type actionError struct {
	status int
	msg    string
}

func (e *actionError) Error() string { return e.msg }

// actionErrorf returns an actionError with the status and the message.
func actionErrorf(status int, format string, args ...any) error {
	return &actionError{
		status: status,
		msg:    fmt.Sprintf(format, args...),
	}
}

// httpStatus returns the HTTP status of err: the status of an
// actionError, else 500.
func httpStatus(err error) int {
	if e, ok := errors.AsType[*actionError](err); ok {
		return e.status
	}
	return http.StatusInternalServerError
}

// connectError makes err into a Connect error, with the code that
// agrees with its HTTP status.
func connectError(err error) error {
	code := connect.CodeInternal
	switch httpStatus(err) {
	case http.StatusBadRequest:
		code = connect.CodeInvalidArgument
	case http.StatusNotFound:
		code = connect.CodeNotFound
	case http.StatusConflict:
		code = connect.CodeAlreadyExists
	case http.StatusBadGateway:
		code = connect.CodeUnavailable
	}
	return connect.NewError(code, err)
}
