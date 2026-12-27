package store

import "errors"

var (
	ErrNotFound      = errors.New("not found")
	ErrConflict      = errors.New("conflict")
	ErrUsernameTaken = errors.New("username already exists")
	ErrInviteInvalid = errors.New("invite is invalid, expired, revoked, or exhausted")
	ErrLastAdmin     = errors.New("at least one enabled administrator must remain")
	ErrInvalidState  = errors.New("invalid state")
)
