package core

import "errors"

// ErrBadID is wrapped by every error about an id that is not a lower-case UUID
// (T16: ids are UUIDs with one text form).
var ErrBadID = errors.New("core: id is not a lower-case UUID")

// ErrBadToolKey is wrapped by every error of ParseToolKey and ToolKeyFromBytes (FG32).
var ErrBadToolKey = errors.New("core: tool key is not in the v1 form")

// ErrBadJSON is wrapped by every error of CanonicalJSON: the input is not JSON that
// RFC 8785 can put into its canonical form (FG32).
var ErrBadJSON = errors.New("core: arguments are not canonical-ready JSON")
