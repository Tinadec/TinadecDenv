package store

import "errors"

var (
	ErrNotFound            = errors.New("store: not found")
	ErrConflict            = errors.New("store: conflict")
	ErrDuplicate           = errors.New("store: duplicate")
	ErrSingletonLocked     = errors.New("store: singleton channel locked")
	ErrMemberQuotaExceeded = errors.New("store: member quota exceeded")
	ErrWorkerQuotaExceeded = errors.New("store: worker device quota exceeded")
	ErrDependencyCycle     = errors.New("store: work dependency cycle detected")
	ErrRefreshTokenReused  = errors.New("store: refresh token reused")
	ErrInvalidRefreshToken = errors.New("store: invalid or expired refresh token")
	ErrPayloadTooLarge     = errors.New("store: payload too large")
	ErrInviteExpired       = errors.New("store: invite expired or exhausted")
	ErrUserBlocked         = errors.New("store: user blocked")
	ErrCannotFriendSelf    = errors.New("store: cannot friend self")
	ErrInvalidState        = errors.New("store: invalid or consumed state")
	ErrLeaseMismatch       = errors.New("store: lease token mismatch or expired")
	ErrUnsupportedMode     = errors.New("store: operation unsupported in current host mode")
)
