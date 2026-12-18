package main

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"connectrpc.com/connect"
)

func TestActionError(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   connect.Code
	}{
		{actionErrorf(http.StatusBadRequest, "bad %s", "name"), http.StatusBadRequest, connect.CodeInvalidArgument},
		{actionErrorf(http.StatusNotFound, "unknown"), http.StatusNotFound, connect.CodeNotFound},
		{actionErrorf(http.StatusConflict, "taken"), http.StatusConflict, connect.CodeAlreadyExists},
		{actionErrorf(http.StatusBadGateway, "git"), http.StatusBadGateway, connect.CodeUnavailable},
		{fmt.Errorf("wrapped: %w", actionErrorf(http.StatusNotFound, "unknown")), http.StatusNotFound, connect.CodeNotFound},
		{errors.New("other"), http.StatusInternalServerError, connect.CodeInternal},
	} {
		if got := httpStatus(tc.err); got != tc.status {
			t.Errorf("httpStatus(%v) = %d, want %d", tc.err, got, tc.status)
		}
		cerr := connectError(tc.err)
		if got := connect.CodeOf(cerr); got != tc.code {
			t.Errorf("connectError(%v) code = %v, want %v", tc.err, got, tc.code)
		}
		if got := cerr.(*connect.Error).Message(); got != tc.err.Error() {
			t.Errorf("connectError(%v) message = %q", tc.err, got)
		}
	}
}
