// Package sample provides a Connect service for ingress experiments.
package sample

import (
	"context"
	"database/sql"
	"slices"

	"connectrpc.com/connect/v2"
	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	samplepb "github.com/block/spectre/internal/sample/pb"
)

// Service serves read-only users, from a ProtoJSON snapshot or a MySQL database.
type Service struct {
	// users returns independent copies of the users with id, or of every user, in order.
	users func(ctx context.Context, id Option[string]) ([]*samplepb.User, error)
}

// New loads sample users from a ProtoJSON ListUsersResponse.
func New(data []byte) (*Service, error) {
	snapshot := &samplepb.ListUsersResponse{}
	if err := protojson.Unmarshal(data, snapshot); err != nil {
		return nil, errors.Wrap(err, "decode sample users")
	}
	seen := make(map[string]bool)
	for _, user := range snapshot.GetUsers() {
		if user.GetId() == "" {
			return nil, errors.New("sample user has no ID")
		}
		if seen[user.GetId()] {
			return nil, errors.New("duplicate sample user ID")
		}
		seen[user.GetId()] = true
	}
	return &Service{users: func(_ context.Context, id Option[string]) ([]*samplepb.User, error) {
		users := []*samplepb.User{}
		for _, user := range snapshot.GetUsers() {
			if want, ok := id.Get(); !ok || user.GetId() == want {
				users = append(users, proto.Clone(user).(*samplepb.User))
			}
		}
		return users, nil
	}}, nil
}

// NewMySQL reads users as ProtoJSON from the users table of database, naming each
// statement's SPECTRE request. Revised, it reads them as selectUsers describes.
func NewMySQL(database *sql.DB, revised bool) *Service {
	return &Service{users: func(ctx context.Context, id Option[string]) ([]*samplepb.User, error) {
		return selectUsers(ctx, database, revised, id)
	}}
}

// GetUser returns one sample user, or InvalidArgument or NotFound for an invalid ID.
func (s *Service) GetUser(ctx context.Context, request *samplepb.GetUserRequest) (*samplepb.GetUserResponse, error) {
	if err := ctx.Err(); err != nil {
		code := connect.CodeCanceled
		if errors.Is(err, context.DeadlineExceeded) {
			code = connect.CodeDeadlineExceeded
		}
		return nil, connect.NewError(code, errors.Wrap(err, "get user").Error())
	}
	if request.GetId() == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, "id is required")
	}
	users, err := s.users(ctx, Some(request.GetId()))
	if err != nil {
		return nil, connect.NewError(connect.CodeUnavailable, err.Error())
	}
	if len(users) == 0 {
		return nil, connect.NewError(connect.CodeNotFound, "user not found")
	}
	return &samplepb.GetUserResponse{User: users[0]}, nil
}

// ListUsers filters by IDs and optional role, preserving fixture order.
func (s *Service) ListUsers(ctx context.Context, request *samplepb.ListUsersRequest) (*samplepb.ListUsersResponse, error) {
	if err := ctx.Err(); err != nil {
		code := connect.CodeCanceled
		if errors.Is(err, context.DeadlineExceeded) {
			code = connect.CodeDeadlineExceeded
		}
		return nil, connect.NewError(code, errors.Wrap(err, "list users").Error())
	}
	users, err := s.users(ctx, None[string]())
	if err != nil {
		return nil, connect.NewError(connect.CodeUnavailable, err.Error())
	}
	// A per-call timestamp ensures integration tests exercise ignored-field comparison.
	response := &samplepb.ListUsersResponse{GeneratedAt: timestamppb.Now()}
	for _, user := range users {
		if len(request.GetIds()) > 0 && !slices.Contains(request.GetIds(), user.GetId()) {
			continue
		}
		if request.Role != nil && !slices.Contains(user.GetRoles(), request.GetRole()) {
			continue
		}
		response.Users = append(response.GetUsers(), user)
	}
	response.TotalCount = int64(len(response.GetUsers()))
	return response, nil
}
