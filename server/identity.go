package server

import (
	"context"
	"errors"
	"net/http"

	"connectrpc.com/connect"

	"github.com/veyraco/fingers/gen/veyra/fingers/engine/v1/enginev1connect"
)

// Role is what a caller of the service is (FG1). A platform gives each of its programs at most one.
type Role uint8

// The roles.
const (
	RoleNone     Role = 0 // nobody: every operation is refused
	RolePlacer   Role = 1 // places runs and stores messages for them: Wake
	RoleRunDoor  Role = 2 // carries the calls of an external loop and of scripts: the three external operations
	RoleOperator Role = 3 // Describe
)

// Identify says who sent a request, from what the connection proves, for example a client certificate. It never believes a
// header that the caller itself can write. An error and RoleNone both mean that the caller is not known.
type Identify func(r *http.Request) (Role, error)

// RoleOf returns the only role that may call an operation of EngineService (FG1). An operation without a line here is closed to
// everybody.
func RoleOf(procedure string) Role {
	switch procedure {
	case enginev1connect.EngineServiceWakeProcedure:
		return RolePlacer
	case enginev1connect.EngineServiceExternalToolCallProcedure, enginev1connect.EngineServiceMirrorSessionProcedure,
		enginev1connect.EngineServiceEndExternalLoopProcedure:
		return RoleRunDoor
	case enginev1connect.EngineServiceDescribeProcedure:
		return RoleOperator
	}
	return RoleNone
}

type roleKey struct{}

// withRole notes the role of the caller for the check in front of the operations.
func withRole(identify Identify, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		role, err := identify(r)
		if err != nil {
			role = RoleNone
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), roleKey{}, role)))
	})
}

// onlyRoles refuses a call of another role before the operation sees the request.
func onlyRoles(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		role, _ := ctx.Value(roleKey{}).(Role)
		if role == RoleNone {
			return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("the caller is not known"))
		}
		if role != RoleOf(req.Spec().Procedure) && role != RolePlacer {
			return nil, connect.NewError(connect.CodePermissionDenied, errors.New("the caller may not call this operation"))
		}
		return next(ctx, req)
	}
}
