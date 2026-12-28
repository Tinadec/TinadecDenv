package shared

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/officebridge"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

const (
	kvKeyRegistrationPolicy = "registration_policy"
	kvKeySelfhostLocalInit  = "selfhost_local_init"
)

type DirectoryMemberDTO struct {
	UserID           string            `json:"user_id"`
	ChannelID        string            `json:"channel_id"`
	Handle           string            `json:"handle"`
	Email            string            `json:"email"`
	DisplayName      string            `json:"display_name"`
	AvatarURL        string            `json:"avatar_url"`
	StatusText       string            `json:"status_text"`
	BaseRole         protocol.BaseRole `json:"base_role"`
	RoleTagIDs       []string          `json:"role_tag_ids"`
	Status           string            `json:"status"`
	Online           bool              `json:"online"`
	Starred          bool              `json:"starred"`
	FriendGroup      string            `json:"friend_group"`
	Note             string            `json:"note"`
	IsFriend         bool              `json:"is_friend"`
	DMConversationID *string           `json:"dm_conversation_id,omitempty"`
	JoinedAt         int64             `json:"joined_at"`
}

type AdminMemberDTO struct {
	ChannelID      string            `json:"channel_id"`
	UserID         string            `json:"user_id"`
	Handle         string            `json:"handle"`
	Email          string            `json:"email"`
	DisplayName    string            `json:"display_name"`
	AvatarURL      string            `json:"avatar_url"`
	BaseRole       protocol.BaseRole `json:"base_role"`
	RoleTagIDs     []string          `json:"role_tag_ids"`
	Status         string            `json:"status"`
	Online         bool              `json:"online"`
	ActiveSessions int               `json:"active_sessions"`
	JoinedAt       int64             `json:"joined_at"`
	UpdatedAt      int64             `json:"updated_at"`
}

type InviteRedemptionDTO struct {
	ID              string  `json:"id"`
	InviteID        string  `json:"invite_id"`
	ChannelID       string  `json:"channel_id"`
	UserID          string  `json:"user_id"`
	UserHandle      string  `json:"user_handle"`
	UserDisplayName string  `json:"user_display_name"`
	Status          string  `json:"status"`
	AdmissionID     *string `json:"admission_id,omitempty"`
	RedeemedAt      int64   `json:"redeemed_at"`
}

type SocialInviteDTO struct {
	ID              string                `json:"id"`
	ChannelID       string                `json:"channel_id"`
	SpaceID         string                `json:"space_id"`
	SpaceName       string                `json:"space_name"`
	Token           string                `json:"token"`
	Code            string                `json:"code"`
	InviteURL       string                `json:"invite_url"`
	DefaultRole     string                `json:"default_role"`
	MaxUses         *int32                `json:"max_uses,omitempty"`
	UsesCount       int32                 `json:"uses_count"`
	ExpiresAt       *int64                `json:"expires_at,omitempty"`
	RequireApproval bool                  `json:"require_approval"`
	Status          string                `json:"status"`
	RevokedAt       *int64                `json:"revoked_at,omitempty"`
	Label           string                `json:"label"`
	CreatedBy       string                `json:"created_by"`
	CreatedByName   string                `json:"created_by_name"`
	CreatedAt       int64                 `json:"created_at"`
	Redemptions     []InviteRedemptionDTO `json:"redemptions"`
}

type AdmissionDTO struct {
	ID             string  `json:"id"`
	ChannelID      string  `json:"channel_id"`
	SpaceID        string  `json:"space_id"`
	UserID         string  `json:"user_id"`
	Handle         string  `json:"handle"`
	Email          string  `json:"email"`
	DisplayName    string  `json:"display_name"`
	InviteID       *string `json:"invite_id,omitempty"`
	InviteCode     *string `json:"invite_code,omitempty"`
	RequestedRole  string  `json:"requested_role"`
	Note           string  `json:"note"`
	Status         string  `json:"status"`
	DecidedBy      *string `json:"decided_by,omitempty"`
	DecisionReason *string `json:"decision_reason,omitempty"`
	DecidedAt      *int64  `json:"decided_at,omitempty"`
	CreatedAt      int64   `json:"created_at"`
}

type SpaceDTO struct {
	ID                string `json:"id"`
	ChannelID         string `json:"channel_id"`
	Name              string `json:"name"`
	Description       string `json:"description"`
	Icon              string `json:"icon"`
	OwnerUserID       string `json:"owner_user_id"`
	OwnerName         string `json:"owner_name,omitempty"`
	MemberCount       int    `json:"member_count,omitempty"`
	ConversationCount int    `json:"conversation_count,omitempty"`
	Archived          bool   `json:"archived"`
	ArchivedAt        *int64 `json:"archived_at,omitempty"`
	CreatedAt         int64  `json:"created_at"`
	UpdatedAt         int64  `json:"updated_at"`
}

type ConversationMemberDetailDTO struct {
	ConversationID string `json:"conversation_id"`
	MemberKind     string `json:"member_kind"`
	MemberID       string `json:"member_id"`
	Role           string `json:"role"`
	Handle         string `json:"handle,omitempty"`
	DisplayName    string `json:"display_name,omitempty"`
	AvatarURL      string `json:"avatar_url,omitempty"`
	Online         bool   `json:"online"`
	JoinedAt       int64  `json:"joined_at"`
}

type ConversationListItemDTO struct {
	protocol.ConversationDto
	SpaceID             string   `json:"space_id"`
	Topic               string   `json:"topic"`
	Description         string   `json:"description"`
	AllowedCompanionIDs []string `json:"allowed_companion_ids"`
	CompanionPolicy     string   `json:"companion_policy"`
	Archived            bool     `json:"archived"`
}

type ConversationDetailDTO struct {
	protocol.ConversationDto
	SpaceID             string                        `json:"space_id"`
	Topic               string                        `json:"topic"`
	Description         string                        `json:"description"`
	AllowedCompanionIDs []string                      `json:"allowed_companion_ids"`
	CompanionPolicy     string                        `json:"companion_policy"`
	Archived            bool                          `json:"archived"`
	Members             []ConversationMemberDetailDTO `json:"members"`
}

// A real-time update is shared, unlike the actor-specific HTTP response.
func (d ConversationDetailDTO) shared() ConversationDetailDTO {
	d.ReadSeq, d.MentionUnread = 0, 0
	d.Pinned, d.Muted, d.NotificationPref = false, false, nil
	return d
}

type AdminConversationDTO struct {
	ID                  string   `json:"id"`
	ChannelID           string   `json:"channel_id"`
	SpaceID             string   `json:"space_id"`
	Kind                string   `json:"kind"`
	Title               string   `json:"title"`
	AvatarURL           string   `json:"avatar_url,omitempty"`
	Topic               string   `json:"topic"`
	Description         string   `json:"description"`
	Visibility          string   `json:"visibility"`
	MemberCount         int      `json:"member_count"`
	CompanionCount      int      `json:"companion_count"`
	AllowedCompanionIDs []string `json:"allowed_companion_ids"`
	CompanionPolicy     string   `json:"companion_policy"`
	Archived            bool     `json:"archived"`
	LastSeq             int64    `json:"last_seq"`
	LastMessageAt       *int64   `json:"last_message_at,omitempty"`
	CreatedBy           string   `json:"created_by"`
	CreatedAt           int64    `json:"created_at"`
	UpdatedAt           int64    `json:"updated_at"`
}

func (s *Server) sqlDB() *sql.DB {
	if sq, ok := s.store.(interface{ DB() *sql.DB }); ok {
		return sq.DB()
	}
	return nil
}

func (s *Server) withSQLiteImmediateTx(ctx context.Context, fn func(tx *sql.Conn) error) error {
	db := s.sqlDB()
	if db == nil {
		return NewHTTPError(http.StatusNotImplemented, "not_implemented", "operation requires SQLite store", nil, nil)
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	if err := fn(conn); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return err
	}
	committed = true
	return nil
}

func validateSpaceOwnershipConn(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, channelID, spaceID string) error {
	spaceID = strings.TrimSpace(spaceID)
	if spaceID == "" {
		return NewHTTPError(http.StatusBadRequest, "validation_error", "space_id is required", nil, nil)
	}
	var ownerChannelID string
	err := q.QueryRowContext(ctx, `SELECT channel_id FROM spaces WHERE id = ?`, spaceID).Scan(&ownerChannelID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return NewHTTPError(http.StatusBadRequest, "invalid_space", "space_id does not exist", nil, nil)
		}
		return err
	}
	if ownerChannelID != channelID {
		return NewHTTPError(http.StatusForbidden, "space_access_denied", "space_id does not belong to this channel", nil, nil)
	}
	return nil
}

func (s *Server) validateSpaceOwnership(ctx context.Context, channelID, spaceID string) error {
	db := s.socialDB()
	if db == nil {
		return nil
	}
	if strings.TrimSpace(spaceID) == channelID {
		_, _ = s.ensureDefaultSpace(ctx, channelID)
	}
	return validateSpaceOwnershipConn(ctx, db, channelID, spaceID)
}

func (s *Server) getRegistrationPolicy(ctx context.Context) string {
	val, err := s.store.GetInstanceKV(ctx, kvKeyRegistrationPolicy)
	if err != nil {
		return "open"
	}
	switch strings.TrimSpace(val) {
	case "open", "invite_only", "approval_required":
		return strings.TrimSpace(val)
	default:
		return "open"
	}
}

func isValidRegistrationPolicy(p string) bool {
	return p == "open" || p == "invite_only" || p == "approval_required"
}

func isValidInviteRole(r string) bool {
	return r == "member" || r == "guest" || r == "admin"
}

func isValidBaseRole(r protocol.BaseRole) bool {
	return r == protocol.BaseRoleOwner || r == protocol.BaseRoleAdmin || r == protocol.BaseRoleMember || r == protocol.BaseRoleGuest
}

func randomHexToken(numBytes int) (string, error) {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func randomSixDigitCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(900000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", 100000+n.Int64()), nil
}

func (s *Server) ensureDefaultSpace(ctx context.Context, channelID string) (SpaceDTO, error) {
	db := s.socialDB()
	ch, err := s.store.GetChannel(ctx, channelID)
	if err != nil {
		return SpaceDTO{}, err
	}
	if db == nil {
		return SpaceDTO{
			ID:          ch.ID,
			ChannelID:   ch.ID,
			Name:        ch.Name,
			Description: ch.Description,
			OwnerUserID: ch.OwnerUserID,
			CreatedAt:   ch.CreatedAt,
			UpdatedAt:   ch.UpdatedAt,
		}, nil
	}
	var sp SpaceDTO
	var archived int
	var archivedAt sql.NullInt64
	err = db.QueryRowContext(ctx, `
		SELECT id, channel_id, name, description, icon, owner_user_id, archived, archived_at, created_at, updated_at
		FROM spaces WHERE id = ?`, ch.ID,
	).Scan(&sp.ID, &sp.ChannelID, &sp.Name, &sp.Description, &sp.Icon, &sp.OwnerUserID, &archived, &archivedAt, &sp.CreatedAt, &sp.UpdatedAt)
	if err == nil {
		sp.Archived = archived != 0
		if archivedAt.Valid {
			v := archivedAt.Int64
			sp.ArchivedAt = &v
		}
		return sp, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return SpaceDTO{}, err
	}
	now := s.clock()
	_, err = db.ExecContext(ctx, `
		INSERT OR IGNORE INTO spaces (id, channel_id, name, description, icon, owner_user_id, archived, created_at, updated_at)
		VALUES (?, ?, ?, ?, '', ?, 0, ?, ?)`,
		ch.ID, ch.ID, ch.Name, ch.Description, ch.OwnerUserID, ch.CreatedAt, now,
	)
	if err != nil {
		return SpaceDTO{}, err
	}
	return SpaceDTO{
		ID:          ch.ID,
		ChannelID:   ch.ID,
		Name:        ch.Name,
		Description: ch.Description,
		OwnerUserID: ch.OwnerUserID,
		CreatedAt:   ch.CreatedAt,
		UpdatedAt:   now,
	}, nil
}

// handleSetupInit initializes a fresh selfhost instance with an admin account, singleton channel,
// default space, General conversation, and local auth enabled (persisted in SQLite).
func (s *Server) handleSetupInit(w http.ResponseWriter, r *http.Request) {
	if s.mode != protocol.HostModeSelfhost {
		WriteProblem(w, http.StatusNotFound, "not_found", "setup/init is only available on denv-selfhost", GetRequestID(r.Context()), nil)
		return
	}
	if s.enforceOfficialAuth {
		WriteProblem(
			w,
			http.StatusForbidden,
			"official_account_required",
			"self-hosted workspaces require binding with a Tinadec Official account (POST /api/v1/setup/official-bind) or an enterprise offline license",
			GetRequestID(r.Context()),
			map[string]any{
				"official_url": s.resolvedOfficialURL(r.Context()),
			},
		)
		return
	}
	ctx := r.Context()
	if _, err := s.store.GetSingletonChannel(ctx); err == nil {
		WriteProblem(w, http.StatusConflict, "singleton_channel_locked", "server is already initialized", GetRequestID(ctx), nil)
		return
	} else if !errors.Is(err, store.ErrNotFound) {
		WriteProblemDetails(w, r, err)
		return
	}

	var req struct {
		WorkspaceName      string              `json:"workspace_name"`
		SpaceName          string              `json:"space_name"`
		Name               string              `json:"name"`
		Description        string              `json:"description"`
		AdminHandle        string              `json:"admin_handle"`
		Handle             string              `json:"handle"`
		AdminEmail         string              `json:"admin_email"`
		Email              string              `json:"email"`
		AdminPassword      string              `json:"admin_password"`
		Password           string              `json:"password"`
		AdminDisplayName   string              `json:"admin_display_name"`
		DisplayName        string              `json:"display_name"`
		RegistrationPolicy string              `json:"registration_policy"`
		DeviceID           string              `json:"device_id"`
		DeviceName         string              `json:"device_name"`
		ClientKind         protocol.ClientKind `json:"client_kind"`
	}
	if err := decodeJSONBody(r, &req, 1<<20); err != nil {
		WriteProblemDetails(w, r, err)
		return
	}

	wsName := strings.TrimSpace(firstNonEmpty(req.WorkspaceName, req.SpaceName, req.Name))
	if wsName == "" {
		wsName = "Tinadec Workspace"
	}
	handle := strings.TrimSpace(firstNonEmpty(req.AdminHandle, req.Handle))
	if err := auth.ValidateHandle(handle); err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	emailRaw := strings.TrimSpace(firstNonEmpty(req.AdminEmail, req.Email))
	email, err := auth.NormalizeAndValidateEmail(emailRaw)
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	password := firstNonEmpty(req.AdminPassword, req.Password)
	if err := auth.ValidatePassword(password); err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	displayName := strings.TrimSpace(firstNonEmpty(req.AdminDisplayName, req.DisplayName))
	if displayName == "" {
		displayName = handle
	}
	regPolicy := strings.TrimSpace(req.RegistrationPolicy)
	if regPolicy == "" {
		regPolicy = "open"
	}
	if !isValidRegistrationPolicy(regPolicy) {
		WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "registration_policy must be open, invite_only, or approval_required", nil, nil))
		return
	}

	pwHash, err := auth.HashPassword(password)
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	nowMs := s.clock()
	userRec := store.UserRecord{
		ID:            protocol.NewID(protocol.IdPrefixUser),
		Handle:        handle,
		Email:         email,
		EmailVerified: true,
		PasswordHash:  pwHash,
		DisplayName:   displayName,
		State:         protocol.UserStateActive,
		CreatedAt:     nowMs,
		UpdatedAt:     nowMs,
	}
	createdUser, err := s.store.CreateUser(ctx, userRec)
	if err != nil {
		if errors.Is(err, store.ErrDuplicate) || errors.Is(err, store.ErrConflict) {
			WriteProblemDetails(w, r, auth.ErrDuplicateUser)
			return
		}
		WriteProblemDetails(w, r, err)
		return
	}

	channelID := protocol.NewID(protocol.IdPrefixChannel)
	ch, err := s.store.CreateChannelSingleton(ctx, store.CreateSingletonChannelParams{
		Channel: store.ChannelRecord{
			ID:                 channelID,
			SingletonLock:      1,
			Name:               wsName,
			Description:        strings.TrimSpace(req.Description),
			DefaultChatStyle:   protocol.ChatStyleBubble,
			OwnerUserID:        createdUser.ID,
			LastOfficialSyncAt: nowMs,
			CreatedAt:          nowMs,
			UpdatedAt:          nowMs,
		},
		OwnerMember: store.ChannelMemberRecord{
			ChannelID:   channelID,
			UserID:      createdUser.ID,
			Handle:      createdUser.Handle,
			DisplayName: createdUser.DisplayName,
			AvatarURL:   createdUser.AvatarURL,
			BaseRole:    protocol.BaseRoleOwner,
			JoinedAt:    nowMs,
			UpdatedAt:   nowMs,
		},
		DefaultConversationID: "cnv_general",
		DefaultConversation:   "General",
	})
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}

	if err := s.store.SetInstanceKV(ctx, kvKeySelfhostLocalInit, "true", nowMs); err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	if err := s.store.SetInstanceKV(ctx, kvKeyRegistrationPolicy, regPolicy, nowMs); err != nil {
		WriteProblemDetails(w, r, err)
		return
	}

	defaultSpace, _ := s.ensureDefaultSpace(ctx, ch.ID)
	if db := s.sqlDB(); db != nil {
		_, _ = db.ExecContext(ctx, `UPDATE conversations SET space_id = ? WHERE id = 'cnv_general' AND space_id = ''`, defaultSpace.ID)
	}

	authResp, err := s.builtInAuth.IssueSessionForUser(ctx, createdUser, req.DeviceID, req.DeviceName, req.ClientKind, ch.ID)
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	pol, _ := s.effectivePolicy(ctx, ch.ID)

	WriteJSON(w, http.StatusCreated, map[string]any{
		"access_token":        authResp.AccessToken,
		"refresh_token":       authResp.RefreshToken,
		"expires_in":          authResp.ExpiresIn,
		"user":                authResp.User,
		"channel":             ch.ToDto(),
		"space":               defaultSpace,
		"policy":              pol,
		"registration_policy": regPolicy,
	})
}

// handleSelfhostPolicyRegister enforces registration_policy & optional invite_code on POST /api/v1/auth/register.
// Returns true if the request was fully handled (response already written), false to fall through to standard Register.
func (s *Server) handleSelfhostPolicyRegister(w http.ResponseWriter, r *http.Request, req protocol.RegisterRequest, inviteCode, note string) bool {
	ctx := r.Context()
	if s.gate != nil && !s.gate.AllowLocalAuth(ctx) {
		return false
	}
	if inviteCode != "" {
		s.handleInviteRedeemForNewUser(w, r, inviteCode, req, note, "", "", "")
		return true
	}

	policy := s.getRegistrationPolicy(ctx)
	switch policy {
	case "open":
		return false
	case "invite_only":
		WriteProblem(w, http.StatusForbidden, "invite_required", "this server requires an invite link or 6-digit invite code to register", GetRequestID(ctx), nil)
		return true
	case "approval_required":
		s.createPendingRegistration(w, r, req, "", "", nil, "member", note)
		return true
	default:
		return false
	}
}

func (s *Server) createPendingRegistration(
	w http.ResponseWriter,
	r *http.Request,
	req protocol.RegisterRequest,
	spaceID string,
	inviteID string,
	inviteCode *string,
	requestedRole string,
	note string,
) {
	ctx := r.Context()
	ch, err := s.store.GetSingletonChannel(ctx)
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	handle := strings.TrimSpace(req.Handle)
	if err := auth.ValidateHandle(handle); err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	email, err := auth.NormalizeAndValidateEmail(req.Email)
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	if err := auth.ValidatePassword(req.Password); err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		displayName = handle
	}
	pwHash, err := auth.HashPassword(req.Password)
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	nowMs := s.clock()
	createdUser, err := s.store.CreateUser(ctx, store.UserRecord{
		ID:            protocol.NewID(protocol.IdPrefixUser),
		Handle:        handle,
		Email:         email,
		EmailVerified: false,
		PasswordHash:  pwHash,
		DisplayName:   displayName,
		State:         protocol.UserStateSuspended, // Pending admin approval
		CreatedAt:     nowMs,
		UpdatedAt:     nowMs,
	})
	if err != nil {
		if errors.Is(err, store.ErrDuplicate) || errors.Is(err, store.ErrConflict) {
			WriteProblemDetails(w, r, auth.ErrDuplicateUser)
			return
		}
		WriteProblemDetails(w, r, err)
		return
	}

	if spaceID == "" {
		spaceID = ch.ID
	}
	if requestedRole == "" {
		requestedRole = "member"
	}
	admID := protocol.NewID("adm_")
	var invIDPtr *string
	if inviteID != "" {
		invIDPtr = &inviteID
	}
	db := s.socialDB()
	if db == nil {
		WriteProblem(w, http.StatusNotImplemented, "not_implemented", "admissions require SQL store", GetRequestID(ctx), nil)
		return
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO member_admissions (
			id, channel_id, space_id, user_id, handle, email, display_name,
			invite_id, invite_code, requested_role, note, status, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?)`,
		admID, ch.ID, spaceID, createdUser.ID, createdUser.Handle, createdUser.Email, createdUser.DisplayName,
		invIDPtr, inviteCode, requestedRole, note, nowMs,
	); err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	if inviteID != "" {
		redID := protocol.NewID("ird_")
		_, _ = db.ExecContext(ctx, `
			INSERT INTO invite_redemptions (
				id, invite_id, channel_id, user_id, user_handle, user_display_name, status, admission_id, redeemed_at
			) VALUES (?, ?, ?, ?, ?, ?, 'pending_approval', ?, ?)`,
			redID, inviteID, ch.ID, createdUser.ID, createdUser.Handle, createdUser.DisplayName, admID, nowMs,
		)
		_, _ = db.ExecContext(ctx, `UPDATE invites SET uses_count = uses_count + 1 WHERE id = ?`, inviteID)
	}

	adm := AdmissionDTO{
		ID:            admID,
		ChannelID:     ch.ID,
		SpaceID:       spaceID,
		UserID:        createdUser.ID,
		Handle:        createdUser.Handle,
		Email:         createdUser.Email,
		DisplayName:   createdUser.DisplayName,
		InviteID:      invIDPtr,
		InviteCode:    inviteCode,
		RequestedRole: requestedRole,
		Note:          note,
		Status:        "pending",
		CreatedAt:     nowMs,
	}
	WriteJSON(w, http.StatusAccepted, map[string]any{
		"status":           "pending_approval",
		"pending_approval": true,
		"admission":        adm,
		"user":             createdUser.ToDto(),
	})
}

func registerSocialAdminRoutes(mux *http.ServeMux, s *Server) {
	// ============================================================
	// 1. ORG MEMBER DIRECTORY
	// ============================================================
	mux.HandleFunc("GET /api/v1/directory/members", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
		starredOnly := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("starred")), "true") || strings.TrimSpace(r.URL.Query().Get("starred")) == "1"
		groupFilter := strings.TrimSpace(r.URL.Query().Get("group"))

		items, groups, err := s.buildDirectoryMembers(ctx, cctx.ChannelID, cctx.Principal.UserID, q, starredOnly, groupFilter)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"items":  items,
			"groups": groups,
		})
	}))

	updateDirPrefs := s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		targetUserID := strings.TrimSpace(r.PathValue("userId"))
		if targetUserID == "" {
			WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "userId is required", nil, nil))
			return
		}
		if _, err := s.store.GetChannelMember(ctx, cctx.ChannelID, targetUserID); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		var req struct {
			Starred     *bool   `json:"starred,omitempty"`
			FriendGroup *string `json:"friend_group,omitempty"`
			Note        *string `json:"note,omitempty"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		db := s.socialDB()
		if db == nil {
			WriteProblem(w, http.StatusNotImplemented, "not_implemented", "directory prefs require SQL store", GetRequestID(ctx), nil)
			return
		}

		var curStarred int
		var curGroup, curNote string
		err := db.QueryRowContext(ctx, `
			SELECT starred, friend_group, note FROM directory_member_prefs
			WHERE owner_user_id = ? AND target_user_id = ?`,
			cctx.Principal.UserID, targetUserID,
		).Scan(&curStarred, &curGroup, &curNote)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			WriteProblemDetails(w, r, err)
			return
		}
		if req.Starred != nil {
			if *req.Starred {
				curStarred = 1
			} else {
				curStarred = 0
			}
		}
		if req.FriendGroup != nil {
			curGroup = strings.TrimSpace(*req.FriendGroup)
		}
		if req.Note != nil {
			curNote = strings.TrimSpace(*req.Note)
		}
		nowMs := s.clock()
		if _, err := db.ExecContext(ctx, `
			INSERT INTO directory_member_prefs (owner_user_id, target_user_id, starred, friend_group, note, updated_at)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(owner_user_id, target_user_id) DO UPDATE SET
				starred = excluded.starred,
				friend_group = excluded.friend_group,
				note = excluded.note,
				updated_at = excluded.updated_at`,
			cctx.Principal.UserID, targetUserID, curStarred, curGroup, curNote, nowMs,
		); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}

		items, _, err := s.buildDirectoryMembers(ctx, cctx.ChannelID, cctx.Principal.UserID, "", false, "")
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		for _, it := range items {
			if it.UserID == targetUserID {
				WriteJSON(w, http.StatusOK, it)
				return
			}
		}
		WriteProblem(w, http.StatusNotFound, "not_found", "member not found", GetRequestID(ctx), nil)
	})
	mux.HandleFunc("PUT /api/v1/directory/members/{userId}/prefs", updateDirPrefs)
	mux.HandleFunc("PATCH /api/v1/directory/members/{userId}/prefs", updateDirPrefs)

	// ============================================================
	// 2. INVITES (LINKS + 6-DIGIT CODES + PREVIEW + REDEEM)
	// ============================================================
	mux.HandleFunc("POST /api/v1/invites", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		if cctx.Member == nil || cctx.Member.BaseRole == protocol.BaseRoleGuest {
			WriteProblem(w, http.StatusForbidden, "forbidden", "guests cannot create invites", GetRequestID(ctx), nil)
			return
		}
		var req struct {
			SpaceID         string `json:"space_id"`
			ExpiresInHours  *int64 `json:"expires_in_hours"`
			MaxUses         *int32 `json:"max_uses"`
			DefaultRole     string `json:"default_role"`
			RequireApproval bool   `json:"require_approval"`
			Label           string `json:"label"`
		}
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		role := strings.TrimSpace(req.DefaultRole)
		if role == "" {
			role = "member"
		}
		if !isValidInviteRole(role) {
			WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "default_role must be member, guest, or admin", nil, nil))
			return
		}
		if role == "admin" && cctx.Member.BaseRole != protocol.BaseRoleOwner && cctx.Member.BaseRole != protocol.BaseRoleAdmin {
			WriteProblem(w, http.StatusForbidden, "forbidden", "only admins can create admin invites", GetRequestID(ctx), nil)
			return
		}

		spaceID := strings.TrimSpace(req.SpaceID)
		if spaceID == "" || spaceID == cctx.ChannelID {
			defaultSp, _ := s.ensureDefaultSpace(ctx, cctx.ChannelID)
			if spaceID == "" {
				spaceID = defaultSp.ID
			}
		}

		db := s.socialDB()
		if db == nil {
			WriteProblem(w, http.StatusNotImplemented, "not_implemented", "invites require SQL store", GetRequestID(ctx), nil)
			return
		}

		nowMs := s.clock()
		var expiresAt *int64
		if req.ExpiresInHours != nil && *req.ExpiresInHours > 0 {
			v := nowMs + (*req.ExpiresInHours)*3600*1000
			expiresAt = &v
		}
		var maxUses *int32
		if req.MaxUses != nil && *req.MaxUses > 0 {
			v := *req.MaxUses
			maxUses = &v
		}

		token, err := randomHexToken(16)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		invID := protocol.NewID(protocol.IdPrefixInvite)
		reqApprInt := 0
		if req.RequireApproval {
			reqApprInt = 1
		}

		err = s.withSocialTx(ctx, func(tx socialQuerier) error {
			if err := validateSpaceOwnershipConn(ctx, tx, cctx.ChannelID, spaceID); err != nil {
				return err
			}
			var code string
			for attempt := 0; attempt < 10; attempt++ {
				c, cErr := randomSixDigitCode()
				if cErr != nil {
					return cErr
				}
				var exists int
				if qErr := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM invites WHERE code = ?`, c).Scan(&exists); qErr != nil {
					return qErr
				}
				if exists == 0 {
					code = c
					break
				}
			}
			if code == "" {
				return NewHTTPError(http.StatusInternalServerError, "internal_error", "failed to allocate unique 6-digit invite code", nil, nil)
			}
			_, err := tx.ExecContext(ctx, `
				INSERT INTO invites (
					id, channel_id, space_id, token, code, default_role, max_uses, uses_count,
					expires_at, require_approval, label, created_by, created_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?)`,
				invID, cctx.ChannelID, spaceID, token, code, role, maxUses,
				expiresAt, reqApprInt, strings.TrimSpace(req.Label), cctx.Principal.UserID, nowMs,
			)
			return err
		})
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}

		dto, err := s.getSocialInviteDTO(ctx, invID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.appendSelfhostAudit(ctx, SelfhostAuditEntry{
			ChannelID:    cctx.ChannelID,
			ActorUserID:  cctx.Principal.UserID,
			ActorHandle:  cctx.Principal.Handle,
			ActorIP:      s.ClientIPString(r),
			Action:       "invite.created",
			ResourceType: "invite",
			ResourceID:   invID,
			Status:       "ok",
			RequestID:    GetRequestID(ctx),
			Metadata: map[string]any{
				"invite_id":       invID,
				"target_space_id": spaceID,
				"target_role":     role,
			},
		})
		WriteJSON(w, http.StatusCreated, dto)
	}))

	mux.HandleFunc("GET /api/v1/invites", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		if cctx.Member == nil || cctx.Member.BaseRole == protocol.BaseRoleGuest {
			WriteProblem(w, http.StatusForbidden, "forbidden", "guests cannot list invites", GetRequestID(ctx), nil)
			return
		}
		spaceFilter := strings.TrimSpace(r.URL.Query().Get("space_id"))
		items, err := s.listSocialInvites(ctx, cctx.ChannelID, spaceFilter)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		isAdmin := cctx.Member.BaseRole == protocol.BaseRoleOwner || cctx.Member.BaseRole == protocol.BaseRoleAdmin
		if !isAdmin {
			filtered := make([]SocialInviteDTO, 0, len(items))
			for _, it := range items {
				if it.CreatedBy != cctx.Principal.UserID {
					continue
				}
				it.Redemptions = nil
				filtered = append(filtered, it)
			}
			items = filtered
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	mux.HandleFunc("DELETE /api/v1/invites/{id}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		invID := r.PathValue("id")
		db := s.socialDB()
		if db == nil {
			WriteProblem(w, http.StatusNotImplemented, "not_implemented", "invites require SQL store", GetRequestID(ctx), nil)
			return
		}
		var createdBy string
		err := db.QueryRowContext(ctx, `SELECT created_by FROM invites WHERE id = ? AND channel_id = ?`, invID, cctx.ChannelID).Scan(&createdBy)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				WriteProblem(w, http.StatusNotFound, "not_found", "invite not found", GetRequestID(ctx), nil)
				return
			}
			WriteProblemDetails(w, r, err)
			return
		}
		if cctx.Member.BaseRole != protocol.BaseRoleOwner && cctx.Member.BaseRole != protocol.BaseRoleAdmin && createdBy != cctx.Principal.UserID {
			WriteProblem(w, http.StatusForbidden, "forbidden", "cannot revoke another member's invite", GetRequestID(ctx), nil)
			return
		}
		nowMs := s.clock()
		if _, err := db.ExecContext(ctx, `UPDATE invites SET revoked_at = COALESCE(revoked_at, ?) WHERE id = ?`, nowMs, invID); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.appendSelfhostAudit(ctx, SelfhostAuditEntry{
			ChannelID:    cctx.ChannelID,
			ActorUserID:  cctx.Principal.UserID,
			ActorHandle:  cctx.Principal.Handle,
			ActorIP:      s.ClientIPString(r),
			Action:       "invite.revoked",
			ResourceType: "invite",
			ResourceID:   invID,
			Status:       "ok",
			RequestID:    GetRequestID(ctx),
			Metadata: map[string]any{
				"invite_id": invID,
			},
		})
		WriteJSON(w, http.StatusOK, map[string]any{
			"revoked":    true,
			"id":         invID,
			"revoked_at": nowMs,
		})
	}))

	// Public preview endpoint (accepts 6-digit code OR link token)
	mux.HandleFunc("GET /api/v1/invites/preview/{code}", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		codeOrToken := strings.TrimSpace(r.PathValue("code"))
		if codeOrToken == "" {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "invite code is required", GetRequestID(ctx), nil)
			return
		}
		inv, err := s.lookupInviteByCodeOrToken(ctx, codeOrToken)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				WriteProblem(w, http.StatusNotFound, "invite_not_found", "invite not found", GetRequestID(ctx), nil)
				return
			}
			WriteProblemDetails(w, r, err)
			return
		}
		valid := inv.Status == "active"
		reason := ""
		if !valid {
			reason = inv.Status
		}
		channelName := inv.SpaceName
		channelDesc := ""
		var memberCount int32
		if ch, cErr := s.store.GetChannel(ctx, inv.ChannelID); cErr == nil {
			if ch.Name != "" {
				channelName = ch.Name
			}
			channelDesc = ch.Description
		}
		if cnt, mErr := s.store.CountChannelMembers(ctx, inv.ChannelID); mErr == nil {
			memberCount = cnt
		}
		inviterHandle := ""
		if mem, mErr := s.store.GetChannelMember(ctx, inv.ChannelID, inv.CreatedBy); mErr == nil {
			inviterHandle = mem.Handle
		}
		spaceID := inv.SpaceID
		if spaceID == "" {
			spaceID = inv.ChannelID
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"valid":               valid,
			"reason":              reason,
			"invite_id":           inv.ID,
			"code":                inv.Code,
			"token":               inv.Token,
			"host_mode":           s.mode,
			"channel_id":          inv.ChannelID,
			"channel_name":        channelName,
			"description":         channelDesc,
			"member_count":        memberCount,
			"space_id":            spaceID,
			"space_name":          inv.SpaceName,
			"inviter_name":        inv.CreatedByName,
			"inviter_handle":      inviterHandle,
			"default_role":        inv.DefaultRole,
			"require_approval":    inv.RequireApproval,
			"expires_at":          inv.ExpiresAt,
			"max_uses":            inv.MaxUses,
			"uses_count":          inv.UsesCount,
			"registration_policy": s.getRegistrationPolicy(ctx),
			"server_url":          requestServerURL(r, s.issuerURL),
		})
	})

	// Redeem invite (works for existing authenticated user OR new registering user!)
	mux.HandleFunc("POST /api/v1/invites/redeem", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			CodeOrToken string              `json:"code_or_token"`
			Code        string              `json:"code"`
			Token       string              `json:"token"`
			Handle      string              `json:"handle"`
			Email       string              `json:"email"`
			Password    string              `json:"password"`
			DisplayName string              `json:"display_name"`
			Note        string              `json:"note"`
			DeviceID    string              `json:"device_id"`
			DeviceName  string              `json:"device_name"`
			ClientKind  protocol.ClientKind `json:"client_kind"`
		}
		if err := decodeJSONBody(r, &body, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		codeOrToken := strings.TrimSpace(firstNonEmpty(body.CodeOrToken, body.Code, body.Token))
		if codeOrToken == "" {
			WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "code_or_token is required", nil, nil))
			return
		}

		// Check if caller is already authenticated
		if tok, ok := extractBearerToken(r); ok {
			p, err := s.authProv.AuthenticateAccessToken(r.Context(), tok)
			if err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			s.handleInviteRedeemForAuthedUser(w, r, codeOrToken, p, strings.TrimSpace(body.Note))
			return
		}

		// Unauthenticated new-user registration via invite
		s.handleInviteRedeemForNewUser(w, r, codeOrToken, protocol.RegisterRequest{
			Handle:      body.Handle,
			Email:       body.Email,
			Password:    body.Password,
			DisplayName: body.DisplayName,
		}, strings.TrimSpace(body.Note), body.DeviceID, body.DeviceName, body.ClientKind)
	})

	// ============================================================
	// 3. SPACES & GROUP / CONVERSATION MANAGEMENT
	// ============================================================
	mux.HandleFunc("GET /api/v1/spaces", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		items, err := s.listSpaces(r.Context(), cctx.ChannelID, false)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	mux.HandleFunc("POST /api/v1/spaces", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		if cctx.Member == nil || cctx.Member.BaseRole == protocol.BaseRoleGuest {
			WriteProblem(w, http.StatusForbidden, "forbidden", "guests cannot create spaces", GetRequestID(ctx), nil)
			return
		}
		var req struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Icon        string `json:"icon"`
		}
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		name := strings.TrimSpace(req.Name)
		if name == "" {
			WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "space name is required", nil, nil))
			return
		}
		db := s.socialDB()
		if db == nil {
			WriteProblem(w, http.StatusNotImplemented, "not_implemented", "spaces require SQL store", GetRequestID(ctx), nil)
			return
		}
		_, _ = s.ensureDefaultSpace(ctx, cctx.ChannelID)
		nowMs := s.clock()
		spID := protocol.NewID("spc_")
		if _, err := db.ExecContext(ctx, `
			INSERT INTO spaces (id, channel_id, name, description, icon, owner_user_id, archived, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?)`,
			spID, cctx.ChannelID, name, strings.TrimSpace(req.Description), strings.TrimSpace(req.Icon), cctx.Principal.UserID, nowMs, nowMs,
		); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		// Seed a default General channel conversation inside the new space
		convID := protocol.NewID(protocol.IdPrefixConversation)
		_, _ = s.store.CreateConversation(ctx, store.ConversationRecord{
			ID:         convID,
			ChannelID:  cctx.ChannelID,
			Kind:       protocol.ConversationKindGroup,
			Title:      "General",
			Visibility: protocol.ConversationVisibilityMembers,
			CreatedBy:  cctx.Principal.UserID,
			CreatedAt:  nowMs,
			UpdatedAt:  nowMs,
		}, []store.ConversationMemberRecord{{
			ConversationID: convID,
			MemberKind:     protocol.PrincipalKindUser,
			MemberID:       cctx.Principal.UserID,
			Role:           "owner",
			JoinedAt:       nowMs,
		}})
		_, _ = db.ExecContext(ctx, `UPDATE conversations SET space_id = ? WHERE id = ?`, spID, convID)

		sp, err := s.getSpaceDTO(ctx, cctx.ChannelID, spID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, sp)
	}))

	mux.HandleFunc("PATCH /api/v1/spaces/{id}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		spID := r.PathValue("id")
		db := s.socialDB()
		if db == nil {
			WriteProblem(w, http.StatusNotImplemented, "not_implemented", "spaces require SQL store", GetRequestID(ctx), nil)
			return
		}
		cur, err := s.getSpaceDTO(ctx, cctx.ChannelID, spID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if cctx.Member.BaseRole != protocol.BaseRoleOwner && cctx.Member.BaseRole != protocol.BaseRoleAdmin && cur.OwnerUserID != cctx.Principal.UserID {
			WriteProblem(w, http.StatusForbidden, "forbidden", "space owner or admin required", GetRequestID(ctx), nil)
			return
		}
		var req struct {
			Name        *string `json:"name,omitempty"`
			Description *string `json:"description,omitempty"`
			Icon        *string `json:"icon,omitempty"`
		}
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if req.Name != nil && strings.TrimSpace(*req.Name) != "" {
			cur.Name = strings.TrimSpace(*req.Name)
		}
		if req.Description != nil {
			cur.Description = strings.TrimSpace(*req.Description)
		}
		if req.Icon != nil {
			cur.Icon = strings.TrimSpace(*req.Icon)
		}
		nowMs := s.clock()
		if _, err := db.ExecContext(ctx, `UPDATE spaces SET name = ?, description = ?, icon = ?, updated_at = ? WHERE id = ? AND channel_id = ?`,
			cur.Name, cur.Description, cur.Icon, nowMs, spID, cctx.ChannelID); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		updated, err := s.getSpaceDTO(ctx, cctx.ChannelID, spID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, updated)
	}))

	mux.HandleFunc("GET /api/v1/conversations/{id}", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		detail, err := s.getConversationDetail(r.Context(), cctx.ChannelID, r.PathValue("id"), cctx.Principal.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, detail)
	}))

	mux.HandleFunc("PATCH /api/v1/conversations/{id}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		convID := r.PathValue("id")
		if _, err := s.store.GetConversation(ctx, cctx.ChannelID, convID, cctx.Principal.UserID); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if !s.canManageConversation(ctx, cctx, convID) {
			WriteProblem(w, http.StatusForbidden, "forbidden", "only the group creator, group admin, or channel admin can update group settings", GetRequestID(ctx), nil)
			return
		}
		var req struct {
			Title               *string                          `json:"title,omitempty"`
			Topic               *string                          `json:"topic,omitempty"`
			Description         *string                          `json:"description,omitempty"`
			AvatarURL           *string                          `json:"avatar_url,omitempty"`
			Visibility          *protocol.ConversationVisibility `json:"visibility,omitempty"`
			SpaceID             *string                          `json:"space_id,omitempty"`
			AllowedCompanionIDs *[]string                        `json:"allowed_companion_ids,omitempty"`
			CompanionPolicy     *string                          `json:"companion_policy,omitempty"`
			Archived            *bool                            `json:"archived,omitempty"`
		}
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		db := s.socialDB()
		if db == nil {
			WriteProblem(w, http.StatusNotImplemented, "not_implemented", "conversation patch requires SQL store", GetRequestID(ctx), nil)
			return
		}
		// Apply only supplied fields: a concurrent icon or topic update must not be
		// reverted by an unrelated rename based on an older detail response.
		fields := make([]string, 0, 9)
		args := make([]any, 0, 12)
		set := func(column string, value any) {
			fields = append(fields, column+" = ?")
			args = append(args, value)
		}
		if req.Title != nil {
			title := strings.TrimSpace(*req.Title)
			if title == "" {
				WriteProblemDetails(w, r, im.ErrValidation)
				return
			}
			set("title", title)
		}
		if req.Topic != nil {
			set("topic", strings.TrimSpace(*req.Topic))
		}
		if req.Description != nil {
			set("description", strings.TrimSpace(*req.Description))
		}
		if req.AvatarURL != nil {
			avatar := strings.TrimSpace(*req.AvatarURL)
			if avatar != "" {
				normalized, err := validateProfileAvatarURL(avatar)
				if err != nil {
					WriteProblemDetails(w, r, err)
					return
				}
				avatar = normalized
			}
			set("avatar_url", avatar)
		}
		if req.Visibility != nil {
			if !req.Visibility.Valid() {
				WriteProblemDetails(w, r, im.ErrValidation)
				return
			}
			set("visibility", string(*req.Visibility))
		}
		var spaceID string
		if req.SpaceID != nil {
			spaceID = strings.TrimSpace(*req.SpaceID)
			if spaceID == "" {
				WriteProblemDetails(w, r, im.ErrValidation)
				return
			}
			if spaceID == cctx.ChannelID {
				if _, err := s.ensureDefaultSpace(ctx, cctx.ChannelID); err != nil {
					WriteProblemDetails(w, r, err)
					return
				}
			}
			set("space_id", spaceID)
		}
		if req.AllowedCompanionIDs != nil {
			raw, err := store.MarshalJSONString(store.NormalizeStringsSet(*req.AllowedCompanionIDs), "[]")
			if err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			set("allowed_companion_ids_json", raw)
		}
		if req.CompanionPolicy != nil {
			policy := strings.TrimSpace(*req.CompanionPolicy)
			if policy != "all" && policy != "allowlist" && policy != "none" {
				WriteProblemDetails(w, r, im.ErrValidation)
				return
			}
			set("companion_policy", policy)
		}
		if req.Archived != nil {
			archived := 0
			if *req.Archived {
				archived = 1
			}
			set("archived", archived)
		}
		if len(fields) == 0 {
			WriteProblemDetails(w, r, im.ErrValidation)
			return
		}
		err := s.withSocialTx(ctx, func(tx socialQuerier) error {
			actualSpace, err := admissionSpace(ctx, tx, db.IsPG(), cctx, convID, false)
			if err != nil {
				return err
			}
			if spaceID != "" && actualSpace != spaceID {
				if err := validateSpaceOwnershipConn(ctx, tx, cctx.ChannelID, spaceID); err != nil {
					return err
				}
				var attached int
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM conversation_members WHERE conversation_id = ? AND member_kind = 'companion'`, convID).Scan(&attached); err != nil {
					return err
				}
				if attached > 0 {
					return im.ErrValidation
				}
			}
			now := s.clock()
			fields = append(fields, "updated_at = CASE WHEN updated_at >= ? THEN updated_at + 1 ELSE ? END")
			args = append(args, now, now, convID, cctx.ChannelID)
			res, err := tx.ExecContext(ctx, "UPDATE conversations SET "+strings.Join(fields, ", ")+" WHERE id = ? AND channel_id = ?", args...)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err == nil && n == 0 {
				return im.ErrConversationNotFound
			}
			return err
		})
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		updated, err := s.getConversationDetail(ctx, cctx.ChannelID, convID, cctx.Principal.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if s.hub != nil {
			s.hub.BroadcastConversationSignal(cctx.ChannelID, convID, "conversation.updated", map[string]any{
				"conversation": updated.shared(),
			})
		}
		meta := map[string]any{
			"conversation_id": convID,
		}
		if req.Archived != nil {
			meta["archived"] = *req.Archived
		}
		s.appendSelfhostAudit(ctx, SelfhostAuditEntry{
			ChannelID:    cctx.ChannelID,
			ActorUserID:  cctx.Principal.UserID,
			ActorHandle:  cctx.Principal.Handle,
			ActorIP:      s.ClientIPString(r),
			Action:       "conversation.updated",
			ResourceType: "conversation",
			ResourceID:   convID,
			Status:       "ok",
			RequestID:    GetRequestID(ctx),
			Metadata:     meta,
		})
		WriteJSON(w, http.StatusOK, updated)
	}))

	mux.HandleFunc("GET /api/v1/conversations/{id}/members", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		detail, err := s.getConversationDetail(r.Context(), cctx.ChannelID, r.PathValue("id"), cctx.Principal.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": detail.Members})
	}))

	mux.HandleFunc("POST /api/v1/conversations/{id}/members", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		convID := r.PathValue("id")
		var req struct {
			conversationMemberInput
			MemberRefs []protocol.PrincipalRef `json:"member_refs"`
			EmitNotice bool                    `json:"emit_notice"`
			NoticeText string                  `json:"notice_text"`
		}
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		refs, err := req.references(req.MemberRefs)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		inserted, members, err := s.admitConversationMembers(ctx, cctx, convID, refs)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		added := len(inserted)
		if added != 0 {
			s.notifyConversationMembers(cctx.ChannelID, convID, "")
		}
		respBody := map[string]any{
			"conversation_id": convID,
			"added":           added,
			"members":         members,
		}
		if (req.EmitNotice || strings.TrimSpace(req.NoticeText) != "") && added > 0 && s.imSvc != nil {
			var addedCompanionIDs, addedUserIDs []string
			for _, ref := range inserted {
				switch ref.Kind {
				case store.ConversationCompanion:
					addedCompanionIDs = append(addedCompanionIDs, ref.ID)
				case protocol.PrincipalKindUser:
					addedUserIDs = append(addedUserIDs, ref.ID)
				}
			}
			actorName := strings.TrimSpace(cctx.Principal.DisplayName)
			if actorName == "" && cctx.Member != nil {
				actorName = strings.TrimSpace(firstNonEmpty(cctx.Member.DisplayName, cctx.Member.Handle))
			}
			if actorName == "" {
				actorName = firstNonEmpty(cctx.Principal.Handle, cctx.Principal.UserID)
			}

			memberNameByKey := make(map[string]string, len(members))
			for _, m := range members {
				name := strings.TrimSpace(firstNonEmpty(m.DisplayName, m.Handle, m.MemberID))
				memberNameByKey[m.MemberKind+":"+m.MemberID] = name
			}

			addedCompNames := make([]string, 0, len(addedCompanionIDs))
			for _, cid := range addedCompanionIDs {
				if n := memberNameByKey["companion:"+cid]; n != "" {
					addedCompNames = append(addedCompNames, n)
				} else {
					addedCompNames = append(addedCompNames, cid)
				}
			}
			addedUserNames := make([]string, 0, len(addedUserIDs))
			for _, uid := range addedUserIDs {
				if n := memberNameByKey["user:"+uid]; n != "" {
					addedUserNames = append(addedUserNames, n)
				} else {
					addedUserNames = append(addedUserNames, uid)
				}
			}

			noticeText := strings.TrimSpace(req.NoticeText)
			if noticeText == "" {
				if len(addedCompNames) > 0 && len(addedUserNames) == 0 {
					noticeText = fmt.Sprintf("%s 邀请了 AI 伙伴 %s 加入群聊，现在可以直接 @%s 发起协作", actorName, strings.Join(addedCompNames, "、"), addedCompNames[0])
				} else if len(addedCompNames) > 0 {
					noticeText = fmt.Sprintf("%s 邀请了 %s 及 AI 伙伴 %s 加入群聊，现在可以直接 @%s 发起协作", actorName, strings.Join(addedUserNames, "、"), strings.Join(addedCompNames, "、"), addedCompNames[0])
				} else if len(addedUserNames) > 0 {
					noticeText = fmt.Sprintf("%s 邀请了 %s 加入群聊", actorName, strings.Join(addedUserNames, "、"))
				} else {
					noticeText = fmt.Sprintf("%s 添加了 %d 位成员加入群聊", actorName, added)
				}
			}

			payloadMap := map[string]json.RawMessage{}
			setRaw := func(k string, v any) {
				if b, mErr := json.Marshal(v); mErr == nil {
					payloadMap[k] = json.RawMessage(b)
				}
			}
			setRaw("notice_type", "conversation_members_added")
			setRaw("actor_user_id", cctx.Principal.UserID)
			setRaw("actor_name", actorName)
			if len(addedCompanionIDs) > 0 {
				setRaw("added_companion_ids", addedCompanionIDs)
				setRaw("added_companion_names", addedCompNames)
			}
			if len(addedUserIDs) > 0 {
				setRaw("added_user_ids", addedUserIDs)
				setRaw("added_user_names", addedUserNames)
			}

			if noticeMsg, _, sendErr := s.imSvc.SendMessage(
				ctx,
				cctx.ChannelID,
				convID,
				cctx.Principal.UserID,
				protocol.MessageSenderKindSystem,
				im.SendMessageInput{
					Kind:        protocol.MessageKindSystem,
					BodyText:    noticeText,
					PayloadJSON: payloadMap,
				},
			); sendErr == nil {
				respBody["notice_message"] = noticeMsg
			}
		}

		WriteJSON(w, http.StatusOK, respBody)
	}))

	mux.HandleFunc("DELETE /api/v1/conversations/{id}/members/{memberId}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		convID := r.PathValue("id")
		memberID := strings.TrimSpace(r.PathValue("memberId"))
		kindFilter := strings.TrimSpace(r.URL.Query().Get("kind"))
		self := memberID == cctx.Principal.UserID && (kindFilter == "" || kindFilter == "user")
		if self {
			kindFilter = "user"
		}
		if kindFilter != "" && kindFilter != "user" && kindFilter != "agent" && kindFilter != "companion" {
			WriteProblemDetails(w, r, im.ErrValidation)
			return
		}
		pg := s.socialDB().IsPG()
		whitelistUpdated := false
		err := s.withSocialTx(ctx, func(tx socialQuerier) error {
			// Serialize guest departures with visibility replacements, which lock
			// the channel membership before the conversation in PostgreSQL.
			guest := false
			if kindFilter == "user" || kindFilter == "" {
				q := `SELECT base_role FROM channel_members WHERE channel_id = ? AND user_id = ?`
				if pg {
					q += ` FOR UPDATE`
				}
				var role string
				err := tx.QueryRowContext(ctx, q, cctx.ChannelID, memberID).Scan(&role)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return err
				}
				guest = role == "guest"
			}
			if self {
				query := `SELECT kind FROM conversations WHERE id = ? AND channel_id = ?`
				if pg {
					query += ` FOR UPDATE`
				}
				var kind string
				if err := tx.QueryRowContext(ctx, query, convID, cctx.ChannelID).Scan(&kind); err != nil {
					if errors.Is(err, sql.ErrNoRows) {
						return im.ErrConversationNotFound
					}
					return err
				}
				if kind != "group" && kind != "announcement" {
					return im.ErrValidation
				}
			} else if _, err := admissionSpace(ctx, tx, pg, cctx, convID, false); err != nil {
				return err
			}
			if kindFilter == "" {
				// Older callers omit kind. Only an unambiguous identity can be removed.
				var n int
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MIN(member_kind), '') FROM conversation_members
					WHERE conversation_id = ? AND member_id = ?`, convID, memberID).Scan(&n, &kindFilter); err != nil {
					return err
				}
				if n > 1 {
					return im.ErrValidation
				}
			}
			if guest && kindFilter == "user" {
				if !self {
					return NewHTTPError(http.StatusConflict, "conflict", "manage guest access via guest visibility", nil, nil)
				}
				res, err := tx.ExecContext(ctx, `DELETE FROM permission_grants
					WHERE channel_id = ? AND subject_kind = 'user' AND subject_id = ?
					AND resource_kind = 'conversation' AND resource_id = ?`, cctx.ChannelID, memberID, convID)
				if err != nil {
					return err
				}
				if n, err := res.RowsAffected(); err != nil {
					return err
				} else if n == 0 {
					return im.ErrForbidden
				}
			}
			res, err := tx.ExecContext(ctx, `DELETE FROM conversation_members
				WHERE conversation_id = ? AND member_kind = ? AND member_id = ? AND role <> 'owner'`, convID, kindFilter, memberID)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n == 0 {
				if self {
					var role string
					err := tx.QueryRowContext(ctx, `SELECT role FROM conversation_members WHERE conversation_id = ? AND member_kind = 'user' AND member_id = ?`, convID, memberID).Scan(&role)
					if err == nil && role == "owner" {
						return im.ErrForbidden
					}
					if err != nil && !errors.Is(err, sql.ErrNoRows) {
						return err
					}
				}
				return NewHTTPError(http.StatusNotFound, "not_found", "conversation member not found", nil, nil)
			}
			// Keep allowed_companion_ids_json in sync so removed companions/agents cannot still be @-triggered.
			if kindFilter == "companion" || kindFilter == "agent" {
				var rawAllowed string
				if err := tx.QueryRowContext(ctx, `SELECT allowed_companion_ids_json FROM conversations WHERE id = ? AND channel_id = ?`, convID, cctx.ChannelID).Scan(&rawAllowed); err == nil {
					var allowed []string
					_ = json.Unmarshal([]byte(rawAllowed), &allowed)
					next := make([]string, 0, len(allowed))
					changed := false
					for _, id := range allowed {
						if id == memberID {
							changed = true
							continue
						}
						next = append(next, id)
					}
					if changed {
						nextRaw, mErr := store.MarshalJSONString(next, "[]")
						if mErr != nil {
							return mErr
						}
						if _, uErr := tx.ExecContext(ctx, `UPDATE conversations SET allowed_companion_ids_json = ?, updated_at = ? WHERE id = ? AND channel_id = ?`, nextRaw, s.clock(), convID, cctx.ChannelID); uErr != nil {
							return uErr
						}
						whitelistUpdated = true
					}
				}
			}
			return nil
		})
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		removedUser := ""
		if kindFilter == "user" {
			removedUser = memberID
		}
		s.notifyConversationMembers(cctx.ChannelID, convID, removedUser)
		if whitelistUpdated && s.hub != nil {
			if updated, uErr := s.getConversationDetail(ctx, cctx.ChannelID, convID, cctx.Principal.UserID); uErr == nil {
				s.hub.BroadcastConversationSignal(cctx.ChannelID, convID, "conversation.updated", map[string]any{
					"conversation": updated.shared(),
				})
			}
		}
		s.appendSelfhostAudit(ctx, SelfhostAuditEntry{
			ChannelID:    cctx.ChannelID,
			ActorUserID:  cctx.Principal.UserID,
			ActorHandle:  cctx.Principal.Handle,
			ActorIP:      s.ClientIPString(r),
			Action:       "conversation.member_removed",
			ResourceType: "conversation",
			ResourceID:   convID,
			Status:       "ok",
			RequestID:    GetRequestID(ctx),
			Metadata: map[string]any{
				"conversation_id": convID,
				"member_id":       memberID,
				"member_kind":     kindFilter,
			},
		})
		WriteJSON(w, http.StatusOK, map[string]any{
			"removed":         true,
			"conversation_id": convID,
			"member_id":       memberID,
			"member_kind":     kindFilter,
		})
	}))

	// ============================================================
	// 4. ADMIN MEMBER MANAGEMENT, KICK DEVICES, POLICY, ADMISSIONS
	// ============================================================
	mux.HandleFunc("GET /api/v1/admin/members", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
		statusFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
		roleFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("role")))
		if statusFilter == "disabled" {
			statusFilter = "suspended"
		}

		items, err := s.listAdminMembers(ctx, cctx.ChannelID, q, statusFilter, roleFilter)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	mux.HandleFunc("POST /api/v1/admin/members", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		var req struct {
			Handle      string            `json:"handle"`
			Email       string            `json:"email"`
			Password    string            `json:"password"`
			DisplayName string            `json:"display_name"`
			BaseRole    protocol.BaseRole `json:"base_role"`
			RoleTagIDs  []string          `json:"role_tag_ids"`
		}
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		handle := strings.TrimSpace(req.Handle)
		if err := auth.ValidateHandle(handle); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		email, err := auth.NormalizeAndValidateEmail(req.Email)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if err := auth.ValidatePassword(req.Password); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		displayName := strings.TrimSpace(req.DisplayName)
		if displayName == "" {
			displayName = handle
		}
		baseRole := req.BaseRole
		if baseRole == "" {
			baseRole = protocol.BaseRoleMember
		}
		if !isValidBaseRole(baseRole) {
			WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "invalid base_role", nil, nil))
			return
		}
		if baseRole == protocol.BaseRoleOwner && cctx.Member.BaseRole != protocol.BaseRoleOwner {
			WriteProblem(w, http.StatusForbidden, "forbidden", "only owner can create another owner", GetRequestID(ctx), nil)
			return
		}
		pwHash, err := auth.HashPassword(req.Password)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		nowMs := s.clock()
		pol, _ := s.effectivePolicy(ctx, cctx.ChannelID)
		maxMembers := pol.MaxMembers
		if maxMembers <= 0 {
			maxMembers = 500
		}
		cleanRoleTagIDs := store.NormalizeStringsSet(req.RoleTagIDs)
		newUserID := protocol.NewID(protocol.IdPrefixUser)

		if s.sqlDB() != nil {
			err = s.withSQLiteImmediateTx(ctx, func(tx *sql.Conn) error {
				// 1. Validate member quota atomically before creating user
				var currentCount int32
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM channel_members WHERE channel_id = ?`, cctx.ChannelID).Scan(&currentCount); err != nil {
					return err
				}
				if currentCount >= maxMembers {
					return auth.ErrMemberQuotaExceeded
				}
				// 2. Validate requested role tags exist in this channel before mutating
				for _, rid := range cleanRoleTagIDs {
					var roleExists int
					if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM role_tags WHERE channel_id = ? AND id = ?`, cctx.ChannelID, rid).Scan(&roleExists); err != nil {
						return err
					}
					if roleExists == 0 {
						return NewHTTPError(http.StatusNotFound, "not_found", "role_tag not found in channel: "+rid, nil, nil)
					}
				}
				// 3. Check duplicate handle/email cleanly before insert
				var dupCount int
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM local_users WHERE LOWER(handle) = LOWER(?) OR LOWER(email) = LOWER(?)`, handle, email).Scan(&dupCount); err != nil {
					return err
				}
				if dupCount > 0 {
					return auth.ErrDuplicateUser
				}
				// 4. Insert user + channel membership + default conversations + role tags atomically
				if _, err := tx.ExecContext(ctx, `
					INSERT INTO local_users (
						id, handle, email, email_verified, password_hash,
						display_name, avatar_url, status_text, state, created_at, updated_at
					) VALUES (?, ?, ?, 1, ?, ?, '', '', 'active', ?, ?)`,
					newUserID, handle, email, pwHash, displayName, nowMs, nowMs,
				); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `
					INSERT INTO channel_members (
						channel_id, user_id, handle, display_name, avatar_url,
						base_role, joined_at, updated_at
					) VALUES (?, ?, ?, ?, '', ?, ?, ?)`,
					cctx.ChannelID, newUserID, handle, displayName, string(baseRole), nowMs, nowMs,
				); err != nil {
					return err
				}
				if baseRole != protocol.BaseRoleGuest {
					convRole := "member"
					if baseRole == protocol.BaseRoleOwner {
						convRole = "owner"
					}
					if _, err := tx.ExecContext(ctx, `
						INSERT OR IGNORE INTO conversation_members (
							conversation_id, member_kind, member_id, role,
							read_seq, mention_unread, pinned, muted, joined_at
						)
						SELECT id, 'user', ?, ?, 0, 0, 0, 0, ?
						FROM conversations WHERE channel_id = ? AND visibility = 'members'`,
						newUserID, convRole, nowMs, cctx.ChannelID,
					); err != nil {
						return err
					}
				}
				for _, rid := range cleanRoleTagIDs {
					if _, err := tx.ExecContext(ctx, `
						INSERT INTO member_role_tags (channel_id, user_id, role_id) VALUES (?, ?, ?)`,
						cctx.ChannelID, newUserID, rid,
					); err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
		} else if pool := s.pgPool(); pool != nil {
			// Atomic PostgreSQL transaction: lock channel row, verify quota & role tags,
			// create user + membership + role tags all-or-nothing (zero orphan users on failure).
			tx, txErr := pool.Begin(ctx)
			if txErr != nil {
				WriteProblemDetails(w, r, txErr)
				return
			}
			committed := false
			defer func() {
				if !committed {
					_ = tx.Rollback(context.Background())
				}
			}()

			var lockedChannelID string
			if err := tx.QueryRow(ctx, `SELECT id FROM channels WHERE id = $1 FOR UPDATE`, cctx.ChannelID).Scan(&lockedChannelID); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					WriteProblemDetails(w, r, store.ErrNotFound)
					return
				}
				WriteProblemDetails(w, r, err)
				return
			}
			var cnt int32
			if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM channel_members WHERE channel_id = $1`, cctx.ChannelID).Scan(&cnt); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			if cnt >= maxMembers {
				WriteProblemDetails(w, r, auth.ErrMemberQuotaExceeded)
				return
			}
			for _, rid := range cleanRoleTagIDs {
				var exists int
				if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM role_tags WHERE channel_id = $1 AND id = $2`, cctx.ChannelID, rid).Scan(&exists); err != nil {
					WriteProblemDetails(w, r, err)
					return
				}
				if exists == 0 {
					WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", fmt.Sprintf("unknown role_tag_id: %s", rid), nil, nil))
					return
				}
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO users (
					id, handle, email, email_verified, password_hash, display_name,
					avatar_url, status_text, state, created_at, updated_at
				) VALUES ($1, $2, $3, TRUE, $4, $5, '', '', 'active', $6, $6)`,
				newUserID, handle, email, pwHash, displayName, nowMs,
			); err != nil {
				var pgErr *pgconn.PgError
				if errors.As(err, &pgErr) && pgErr.Code == "23505" {
					WriteProblemDetails(w, r, auth.ErrDuplicateUser)
					return
				}
				WriteProblemDetails(w, r, err)
				return
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO channel_members (
					channel_id, user_id, handle, display_name, avatar_url, base_role, joined_at, updated_at
				) VALUES ($1, $2, $3, $4, '', $5, $6, $6)`,
				cctx.ChannelID, newUserID, handle, displayName, string(baseRole), nowMs,
			); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			for _, rid := range cleanRoleTagIDs {
				if _, err := tx.Exec(ctx, `
					INSERT INTO member_role_tags (channel_id, user_id, role_id) VALUES ($1, $2, $3)`,
					cctx.ChannelID, newUserID, rid,
				); err != nil {
					WriteProblemDetails(w, r, err)
					return
				}
			}
			if err := tx.Commit(ctx); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			committed = true
		} else {
			// Generic non-SQLite/non-PG store fallback: pre-validate quota & role tags,
			// and explicitly roll back created user (and membership if created) on any error.
			cnt, cntErr := s.store.CountChannelMembers(ctx, cctx.ChannelID)
			if cntErr != nil {
				WriteProblemDetails(w, r, cntErr)
				return
			}
			if cnt >= maxMembers {
				WriteProblemDetails(w, r, auth.ErrMemberQuotaExceeded)
				return
			}
			if len(cleanRoleTagIDs) > 0 {
				existingTags, tErr := s.store.ListRoleTags(ctx, cctx.ChannelID)
				if tErr != nil {
					WriteProblemDetails(w, r, tErr)
					return
				}
				knownTags := make(map[string]struct{}, len(existingTags))
				for _, t := range existingTags {
					knownTags[t.ID] = struct{}{}
				}
				for _, rid := range cleanRoleTagIDs {
					if _, ok := knownTags[rid]; !ok {
						WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", fmt.Sprintf("unknown role_tag_id: %s", rid), nil, nil))
						return
					}
				}
			}
			createdUser, err := s.store.CreateUser(ctx, store.UserRecord{
				ID:            newUserID,
				Handle:        handle,
				Email:         email,
				EmailVerified: true,
				PasswordHash:  pwHash,
				DisplayName:   displayName,
				State:         protocol.UserStateActive,
				CreatedAt:     nowMs,
				UpdatedAt:     nowMs,
			})
			if err != nil {
				if errors.Is(err, store.ErrDuplicate) || errors.Is(err, store.ErrConflict) {
					WriteProblemDetails(w, r, auth.ErrDuplicateUser)
					return
				}
				WriteProblemDetails(w, r, err)
				return
			}
			_, _, err = s.store.JoinChannelWithQuotaCheck(ctx, cctx.ChannelID, "", store.ChannelMemberRecord{
				ChannelID:   cctx.ChannelID,
				UserID:      createdUser.ID,
				Handle:      createdUser.Handle,
				DisplayName: createdUser.DisplayName,
				AvatarURL:   createdUser.AvatarURL,
				BaseRole:    baseRole,
				RoleTagIDs:  []string{},
				JoinedAt:    nowMs,
				UpdatedAt:   nowMs,
			}, maxMembers, nowMs)
			if err != nil {
				s.rollbackAdminCreatedUser(ctx, cctx.ChannelID, createdUser.ID, false)
				WriteProblemDetails(w, r, err)
				return
			}
			if len(cleanRoleTagIDs) > 0 {
				if err := s.permSvc.AssignMemberRoleTags(ctx, cctx.ChannelID, cctx.Principal.UserID, createdUser.ID, cleanRoleTagIDs); err != nil {
					s.rollbackAdminCreatedUser(ctx, cctx.ChannelID, createdUser.ID, true)
					WriteProblemDetails(w, r, err)
					return
				}
			}
		}

		dto, err := s.getAdminMember(ctx, cctx.ChannelID, newUserID)
		if err != nil {
			// Generic non-SQLite/non-PG Store path fallback: user + membership + role tags already succeeded,
			// so construct and return the complete AdminMemberDTO directly instead of failing after commit.
			tagsOut := cleanRoleTagIDs
			if tagsOut == nil {
				tagsOut = []string{}
			}
			dto = AdminMemberDTO{
				ChannelID:      cctx.ChannelID,
				UserID:         newUserID,
				Handle:         handle,
				Email:          email,
				DisplayName:    displayName,
				AvatarURL:      "",
				BaseRole:       baseRole,
				RoleTagIDs:     tagsOut,
				Status:         string(protocol.UserStateActive),
				Online:         s.hub != nil && s.hub.IsUserOnline(cctx.ChannelID, newUserID),
				ActiveSessions: 0,
				JoinedAt:       nowMs,
				UpdatedAt:      nowMs,
			}
		}
		WriteJSON(w, http.StatusCreated, dto)
	}))

	mux.HandleFunc("PATCH /api/v1/admin/members/{id}", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		targetID := strings.TrimSpace(r.PathValue("id"))
		mem, err := s.store.GetChannelMember(ctx, cctx.ChannelID, targetID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		var req struct {
			BaseRole    *protocol.BaseRole `json:"base_role,omitempty"`
			Status      *string            `json:"status,omitempty"`
			Disabled    *bool              `json:"disabled,omitempty"`
			DisplayName *string            `json:"display_name,omitempty"`
			RoleTagIDs  *[]string          `json:"role_tag_ids,omitempty"`
		}
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		sdb := s.socialDB()
		if sdb == nil {
			WriteProblem(w, http.StatusNotImplemented, "not_implemented", "member update requires SQL store", GetRequestID(ctx), nil)
			return
		}

		if req.BaseRole != nil && !isValidBaseRole(*req.BaseRole) {
			WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "invalid base_role", nil, nil))
			return
		}

		var desiredState string
		if req.Status != nil {
			st := strings.ToLower(strings.TrimSpace(*req.Status))
			if st == "disabled" {
				st = "suspended"
			}
			if st != "active" && st != "suspended" {
				WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "status must be active or suspended", nil, nil))
				return
			}
			desiredState = st
		} else if req.Disabled != nil {
			if *req.Disabled {
				desiredState = "suspended"
			} else {
				desiredState = "active"
			}
		}

		nowMs := s.clock()
		shouldKick := false

		usersTable := sdb.UsersTable()
		sessionsTable := sdb.SessionsTable()
		var oldRoleStr string
		err = s.withSocialTx(ctx, func(tx socialQuerier) error {
			// Re-read authoritative base_role inside transaction to avoid concurrent last-owner race.
			var curRoleStr string
			if err := tx.QueryRowContext(ctx, `SELECT base_role FROM channel_members WHERE channel_id = ? AND user_id = ?`, cctx.ChannelID, targetID).Scan(&curRoleStr); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return store.ErrNotFound
				}
				return err
			}
			oldRoleStr = curRoleStr
			curRole := protocol.BaseRole(curRoleStr)
			if req.BaseRole != nil {
				if !isValidBaseRole(*req.BaseRole) {
					return NewHTTPError(http.StatusBadRequest, "validation_error", "invalid base_role", nil, nil)
				}
				// Block non-owners from escalating anyone (including self) to owner.
				if *req.BaseRole == protocol.BaseRoleOwner && cctx.Member.BaseRole != protocol.BaseRoleOwner {
					return NewHTTPError(http.StatusForbidden, "only_owner_can_grant_owner", "only the channel owner can grant owner role", nil, nil)
				}
			}
			demotingOwner := curRole == protocol.BaseRoleOwner && req.BaseRole != nil && *req.BaseRole != protocol.BaseRoleOwner
			disablingOwner := curRole == protocol.BaseRoleOwner && desiredState == "suspended"

			if demotingOwner || disablingOwner {
				var otherActiveOwners int
				if err := tx.QueryRowContext(ctx, `
					SELECT COUNT(*)
					FROM channel_members cm
					LEFT JOIN `+usersTable+` u ON u.id = cm.user_id
					WHERE cm.channel_id = ?
					  AND cm.base_role = 'owner'
					  AND cm.user_id != ?
					  AND COALESCE(u.state, 'active') = 'active'`,
					cctx.ChannelID, targetID,
				).Scan(&otherActiveOwners); err != nil {
					return err
				}
				if otherActiveOwners == 0 {
					return NewHTTPError(http.StatusConflict, "last_owner_cannot_be_demoted", "cannot demote or disable the last active owner", nil, nil)
				}
				if cctx.Member.BaseRole != protocol.BaseRoleOwner {
					return NewHTTPError(http.StatusForbidden, "forbidden", "only owner can demote or disable an owner", nil, nil)
				}
			}

			if desiredState == "suspended" && targetID == cctx.Principal.UserID {
				return NewHTTPError(http.StatusBadRequest, "validation_error", "cannot disable your own account", nil, nil)
			}

			if req.BaseRole != nil {
				if _, err := tx.ExecContext(ctx, `UPDATE channel_members SET base_role = ?, updated_at = ? WHERE channel_id = ? AND user_id = ?`,
					string(*req.BaseRole), nowMs, cctx.ChannelID, targetID); err != nil {
					return err
				}
			}
			if req.DisplayName != nil && strings.TrimSpace(*req.DisplayName) != "" {
				dn := strings.TrimSpace(*req.DisplayName)
				if _, err := tx.ExecContext(ctx, `UPDATE channel_members SET display_name = ?, updated_at = ? WHERE channel_id = ? AND user_id = ?`, dn, nowMs, cctx.ChannelID, targetID); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `UPDATE `+usersTable+` SET display_name = ?, updated_at = ? WHERE id = ?`, dn, nowMs, targetID); err != nil {
					return err
				}
			}
			if desiredState != "" {
				if _, err := tx.ExecContext(ctx, `UPDATE `+usersTable+` SET state = ?, updated_at = ? WHERE id = ?`, desiredState, nowMs, targetID); err != nil {
					return err
				}
				if desiredState == "suspended" {
					if _, err := tx.ExecContext(ctx, `
						UPDATE `+sessionsTable+`
						SET revoked_at = COALESCE(revoked_at, ?)
						WHERE user_id = ? AND revoked_at IS NULL`, nowMs, targetID); err != nil {
						return err
					}
					shouldKick = true
				}
			}
			_ = mem
			return nil
		})
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if shouldKick && s.hub != nil {
			s.hub.EvictUser(targetID, "admin_disable_member")
		}

		if req.RoleTagIDs != nil {
			if err := s.permSvc.AssignMemberRoleTags(ctx, cctx.ChannelID, cctx.Principal.UserID, targetID, *req.RoleTagIDs); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
		}

		dto, err := s.getAdminMember(ctx, cctx.ChannelID, targetID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		meta := map[string]any{
			"target_user_id": targetID,
			"old_role":       oldRoleStr,
			"new_role":       string(dto.BaseRole),
		}
		if desiredState != "" {
			meta["state"] = desiredState
		}
		s.appendSelfhostAudit(ctx, SelfhostAuditEntry{
			ChannelID:    cctx.ChannelID,
			ActorUserID:  cctx.Principal.UserID,
			ActorHandle:  cctx.Principal.Handle,
			ActorIP:      s.ClientIPString(r),
			Action:       "admin.member.updated",
			ResourceType: "member",
			ResourceID:   targetID,
			Status:       "ok",
			RequestID:    GetRequestID(ctx),
			Metadata:     meta,
		})
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("POST /api/v1/admin/members/{id}/kick-devices", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		targetID := strings.TrimSpace(r.PathValue("id"))
		if _, err := s.store.GetChannelMember(ctx, cctx.ChannelID, targetID); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		revoked, kicked := s.revokeAllSessionsAndKick(ctx, targetID, s.clock())
		s.appendSelfhostAudit(ctx, SelfhostAuditEntry{
			ChannelID:    cctx.ChannelID,
			ActorUserID:  cctx.Principal.UserID,
			ActorHandle:  cctx.Principal.Handle,
			ActorIP:      s.ClientIPString(r),
			Action:       "admin.member.devices_kicked",
			ResourceType: "member",
			ResourceID:   targetID,
			Status:       "ok",
			RequestID:    GetRequestID(ctx),
			Metadata: map[string]any{
				"target_user_id": targetID,
				"revoked_count":  revoked,
				"evicted_count":  kicked,
			},
		})
		WriteJSON(w, http.StatusOK, map[string]any{
			"user_id":          targetID,
			"revoked_sessions": revoked,
			"disconnected_ws":  kicked,
		})
	}))

	mux.HandleFunc("GET /api/v1/admin/registration-policy", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, _ ChannelContext) {
		WriteJSON(w, http.StatusOK, map[string]any{
			"policy":     s.getRegistrationPolicy(r.Context()),
			"updated_at": s.clock(),
		})
	}))

	mux.HandleFunc("PUT /api/v1/admin/registration-policy", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req struct {
			Policy string `json:"policy"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		pol := strings.TrimSpace(req.Policy)
		if !isValidRegistrationPolicy(pol) {
			WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "policy must be open, invite_only, or approval_required", nil, nil))
			return
		}
		nowMs := s.clock()
		if err := s.store.SetInstanceKV(r.Context(), kvKeyRegistrationPolicy, pol, nowMs); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.appendSelfhostAudit(r.Context(), SelfhostAuditEntry{
			ChannelID:    cctx.ChannelID,
			ActorUserID:  cctx.Principal.UserID,
			ActorHandle:  cctx.Principal.Handle,
			ActorIP:      s.ClientIPString(r),
			Action:       "admin.registration_policy.updated",
			ResourceType: "channel",
			ResourceID:   cctx.ChannelID,
			Status:       "ok",
			RequestID:    GetRequestID(r.Context()),
			Metadata: map[string]any{
				"policy_mode": pol,
			},
		})
		WriteJSON(w, http.StatusOK, map[string]any{
			"policy":     pol,
			"updated_at": nowMs,
		})
	}))

	mux.HandleFunc("GET /api/v1/admin/admissions", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		statusFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
		items, err := s.listAdmissions(r.Context(), cctx.ChannelID, statusFilter)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	mux.HandleFunc("POST /api/v1/admin/admissions/{id}/approve", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		admID := r.PathValue("id")
		var req struct {
			Role   string `json:"role,omitempty"`
			Reason string `json:"reason,omitempty"`
		}
		if raw, _ := readRawBody(r, 64<<10); len(strings.TrimSpace(string(raw))) > 0 {
			_ = decodeRawJSON(raw, &req)
		}
		adm, err := s.decideAdmission(ctx, cctx.ChannelID, admID, cctx.Principal.UserID, true, strings.TrimSpace(req.Role), strings.TrimSpace(req.Reason))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.appendSelfhostAudit(ctx, SelfhostAuditEntry{
			ChannelID:    cctx.ChannelID,
			ActorUserID:  cctx.Principal.UserID,
			ActorHandle:  cctx.Principal.Handle,
			ActorIP:      s.ClientIPString(r),
			Action:       "admin.admission.approved",
			ResourceType: "member",
			ResourceID:   admID,
			Status:       "ok",
			RequestID:    GetRequestID(ctx),
			Metadata: map[string]any{
				"admission_id": admID,
				"target_role":  strings.TrimSpace(req.Role),
				"reason":       strings.TrimSpace(req.Reason),
			},
		})
		WriteJSON(w, http.StatusOK, adm)
	}))

	mux.HandleFunc("POST /api/v1/admin/admissions/{id}/reject", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		admID := r.PathValue("id")
		var req struct {
			Reason string `json:"reason,omitempty"`
		}
		if raw, _ := readRawBody(r, 64<<10); len(strings.TrimSpace(string(raw))) > 0 {
			_ = decodeRawJSON(raw, &req)
		}
		adm, err := s.decideAdmission(ctx, cctx.ChannelID, admID, cctx.Principal.UserID, false, "", strings.TrimSpace(req.Reason))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.appendSelfhostAudit(ctx, SelfhostAuditEntry{
			ChannelID:    cctx.ChannelID,
			ActorUserID:  cctx.Principal.UserID,
			ActorHandle:  cctx.Principal.Handle,
			ActorIP:      s.ClientIPString(r),
			Action:       "admin.admission.rejected",
			ResourceType: "member",
			ResourceID:   admID,
			Status:       "ok",
			RequestID:    GetRequestID(ctx),
			Metadata: map[string]any{
				"admission_id": admID,
				"reason":       strings.TrimSpace(req.Reason),
			},
		})
		WriteJSON(w, http.StatusOK, adm)
	}))

	// ============================================================
	// 5. ADMIN SPACES & CONVERSATIONS OVERVIEW
	// ============================================================
	mux.HandleFunc("GET /api/v1/admin/spaces", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		items, err := s.listSpaces(r.Context(), cctx.ChannelID, true)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	archiveSpaceHandler := func(defaultArchived bool) http.HandlerFunc {
		return s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
			ctx := r.Context()
			spID := r.PathValue("id")
			archived := defaultArchived
			if raw, _ := readRawBody(r, 64<<10); len(strings.TrimSpace(string(raw))) > 0 {
				var body struct {
					Archived *bool `json:"archived,omitempty"`
				}
				if err := decodeRawJSON(raw, &body); err == nil && body.Archived != nil {
					archived = *body.Archived
				}
			}
			db := s.socialDB()
			if db == nil {
				WriteProblem(w, http.StatusNotImplemented, "not_implemented", "space archive requires SQL store", GetRequestID(ctx), nil)
				return
			}
			_, _ = s.ensureDefaultSpace(ctx, cctx.ChannelID)
			nowMs := s.clock()
			var archivedInt int
			var archivedAt *int64
			if archived {
				archivedInt = 1
				archivedAt = &nowMs
			}
			res, err := db.ExecContext(ctx, `UPDATE spaces SET archived = ?, archived_at = ?, updated_at = ? WHERE id = ? AND channel_id = ?`,
				archivedInt, archivedAt, nowMs, spID, cctx.ChannelID)
			if err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			if n, _ := res.RowsAffected(); n == 0 {
				WriteProblem(w, http.StatusNotFound, "not_found", "space not found", GetRequestID(ctx), nil)
				return
			}
			dto, err := s.getSpaceDTO(ctx, cctx.ChannelID, spID)
			if err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			WriteJSON(w, http.StatusOK, dto)
		})
	}
	mux.HandleFunc("POST /api/v1/admin/spaces/{id}/archive", archiveSpaceHandler(true))
	mux.HandleFunc("POST /api/v1/admin/spaces/{id}/unarchive", archiveSpaceHandler(false))

	mux.HandleFunc("POST /api/v1/admin/spaces/{id}/transfer", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		spID := r.PathValue("id")
		var req struct {
			NewOwnerUserID string `json:"new_owner_user_id"`
			OwnerUserID    string `json:"owner_user_id"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		newOwner := strings.TrimSpace(firstNonEmpty(req.NewOwnerUserID, req.OwnerUserID))
		if newOwner == "" {
			WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "new_owner_user_id is required", nil, nil))
			return
		}
		if _, err := s.store.GetChannelMember(ctx, cctx.ChannelID, newOwner); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		db := s.socialDB()
		if db == nil {
			WriteProblem(w, http.StatusNotImplemented, "not_implemented", "space transfer requires SQL store", GetRequestID(ctx), nil)
			return
		}
		_, _ = s.ensureDefaultSpace(ctx, cctx.ChannelID)
		nowMs := s.clock()
		if spID == cctx.ChannelID {
			if cctx.Member == nil || cctx.Member.BaseRole != protocol.BaseRoleOwner {
				WriteProblem(w, http.StatusForbidden, "forbidden", "only the channel owner can transfer ownership of the default space", GetRequestID(ctx), nil)
				return
			}
			if err := s.transferChannelOwnershipTx(ctx, r, cctx, newOwner); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			dto, err := s.getSpaceDTO(ctx, cctx.ChannelID, spID)
			if err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			WriteJSON(w, http.StatusOK, dto)
			return
		}
		if err := s.withSocialTx(ctx, func(tx socialQuerier) error {
			res, err := tx.ExecContext(ctx, `UPDATE spaces SET owner_user_id = ?, updated_at = ? WHERE id = ? AND channel_id = ?`,
				newOwner, nowMs, spID, cctx.ChannelID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return NewHTTPError(http.StatusNotFound, "not_found", "space not found", nil, nil)
			}
			return nil
		}); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.appendSelfhostAudit(ctx, SelfhostAuditEntry{
			ChannelID:    cctx.ChannelID,
			ActorUserID:  cctx.Principal.UserID,
			ActorHandle:  cctx.Principal.Handle,
			ActorIP:      s.ClientIPString(r),
			Action:       "admin.space.transferred",
			ResourceType: "space",
			ResourceID:   spID,
			Status:       "ok",
			RequestID:    GetRequestID(ctx),
			Metadata: map[string]any{
				"target_space_id": spID,
				"new_owner_id":    newOwner,
			},
		})
		dto, err := s.getSpaceDTO(ctx, cctx.ChannelID, spID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("GET /api/v1/admin/conversations", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		items, err := s.listAdminConversations(ctx, cctx.ChannelID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	mux.HandleFunc("GET "+protocol.ApiRouteConversationDeletions, s.authMW.authenticateChannel(s.conversationDeletions))

	mux.HandleFunc("DELETE /api/v1/conversations/{id}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		convID := strings.TrimSpace(r.PathValue("id"))
		if convID == "" {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "conversation id is required", GetRequestID(ctx), nil)
			return
		}
		if _, err := s.store.GetConversation(ctx, cctx.ChannelID, convID, cctx.Principal.UserID); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if !s.canManageConversation(ctx, cctx, convID) {
			WriteProblem(w, http.StatusForbidden, "forbidden", "only the group creator, group admin, or channel admin can delete this group", GetRequestID(ctx), nil)
			return
		}
		db := s.socialDB()
		if db == nil {
			WriteProblem(w, http.StatusNotImplemented, "not_implemented", "conversation deletion requires SQL store", GetRequestID(ctx), nil)
			return
		}
		var kind string
		if err := db.QueryRowContext(ctx, `SELECT kind FROM conversations WHERE id = ? AND channel_id = ?`, convID, cctx.ChannelID).Scan(&kind); err != nil {
			WriteProblem(w, http.StatusNotFound, "not_found", "conversation not found", GetRequestID(ctx), nil)
			return
		}
		if kind == string(protocol.ConversationKindAgentDM) || kind == string(protocol.ConversationKindMemberDM) {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "direct message conversations cannot be dissolved", GetRequestID(ctx), nil)
			return
		}
		var notifyDeleted func(map[string]struct{})
		var readers map[string]struct{}
		err := s.withSocialTx(ctx, func(tx socialQuerier) error {
			if _, err := admissionSpace(ctx, tx, db.IsPG(), cctx, convID, false); err != nil {
				return err
			}
			if s.hub != nil {
				notifyDeleted = s.hub.PrepareConversationDeletion(cctx.ChannelID, convID)
			}
			if notifyDeleted == nil {
				if _, err := tx.ExecContext(ctx, store.InsertConversationDeletions, cctx.ChannelID, convID); err != nil {
					return err
				}
			} else {
				// Notify exactly the readers recorded under the group lock, never an earlier permission snapshot.
				rows, err := tx.QueryContext(ctx, store.InsertConversationDeletions+` RETURNING user_id`, cctx.ChannelID, convID)
				if err != nil {
					return err
				}
				defer rows.Close()
				readers = make(map[string]struct{})
				for rows.Next() {
					var uid string
					if err := rows.Scan(&uid); err != nil {
						return err
					}
					readers[uid] = struct{}{}
				}
				if err := rows.Err(); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM permission_grants
				WHERE channel_id = ? AND resource_kind = 'conversation' AND resource_id = ?`, cctx.ChannelID, convID); err != nil {
				return err
			}
			res, err := tx.ExecContext(ctx, `DELETE FROM conversations WHERE id = ? AND channel_id = ?`, convID, cctx.ChannelID)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err == nil && n == 0 {
				return im.ErrConversationNotFound
			}
			return err
		})
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if notifyDeleted != nil {
			notifyDeleted(readers)
		}
		s.appendSelfhostAudit(ctx, SelfhostAuditEntry{
			ChannelID:    cctx.ChannelID,
			ActorUserID:  cctx.Principal.UserID,
			ActorHandle:  cctx.Principal.Handle,
			ActorIP:      s.ClientIPString(r),
			Action:       "conversation.deleted",
			ResourceType: "conversation",
			ResourceID:   convID,
			Status:       "ok",
			RequestID:    GetRequestID(ctx),
			Metadata: map[string]any{
				"conversation_id": convID,
			},
		})
		WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "conversation_id": convID})
	}))
}

func (s *Server) conversationDeletions(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
	ctx := r.Context()
	query, err := url.ParseQuery(r.URL.RawQuery)
	ids := query["conversation_id"]
	if err != nil || len(ids) == 0 || len(ids) > 64 {
		WriteProblem(w, http.StatusBadRequest, "validation_error", "expected 1 to 64 conversation IDs", GetRequestID(ctx), nil)
		return
	}
	args := make([]any, 2+len(ids))
	args[0], args[1] = cctx.ChannelID, cctx.Principal.UserID
	for i, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "conversation ID cannot be empty", GetRequestID(ctx), nil)
			return
		}
		args[i+2] = id
	}
	db := s.socialDB()
	if db == nil {
		WriteProblem(w, http.StatusNotImplemented, "not_implemented", "conversation deletion requires SQL store", GetRequestID(ctx), nil)
		return
	}
	rows, err := db.QueryContext(ctx, `SELECT d.conversation_id FROM conversation_deletions d
		WHERE d.channel_id = ? AND d.user_id = ? AND d.conversation_id IN (?`+strings.Repeat(",?", len(ids)-1)+`)
		AND NOT EXISTS (SELECT 1 FROM conversations c WHERE c.channel_id = d.channel_id AND c.id = d.conversation_id)
		ORDER BY d.conversation_id`, args...)
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	defer rows.Close()
	deleted := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		deleted = append(deleted, id)
	}
	if err := rows.Err(); err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	WriteJSON(w, http.StatusOK, protocol.ConversationDeletionsResponse{
		ChannelID: cctx.ChannelID, UserID: cctx.Principal.UserID, ConversationIds: deleted,
	})
}

func (s *Server) canManageConversation(ctx context.Context, cctx ChannelContext, convID string) bool {
	if cctx.Member != nil && (cctx.Member.BaseRole == protocol.BaseRoleOwner || cctx.Member.BaseRole == protocol.BaseRoleAdmin) {
		return true
	}
	if cctx.Member == nil || cctx.Member.BaseRole == protocol.BaseRoleGuest {
		return false
	}
	db := s.socialDB()
	if db == nil {
		return false
	}
	var memberRole string
	if err := db.QueryRowContext(ctx, `SELECT role FROM conversation_members WHERE conversation_id = ? AND member_kind = 'user' AND member_id = ?`, convID, cctx.Principal.UserID).Scan(&memberRole); err == nil {
		mr := strings.ToLower(strings.TrimSpace(memberRole))
		if mr == "owner" || mr == "admin" {
			return true
		}
		// Only honor created_by if the creator is still an active member of this conversation.
		var createdBy string
		if cErr := db.QueryRowContext(ctx, `SELECT created_by FROM conversations WHERE id = ? AND channel_id = ?`, convID, cctx.ChannelID).Scan(&createdBy); cErr == nil {
			if createdBy != "" && createdBy == cctx.Principal.UserID {
				return true
			}
		}
	}
	return false
}

type adminMemberUserDeleter interface {
	DeleteUser(ctx context.Context, userID string) error
}

type adminMemberChannelDeleter interface {
	DeleteChannelMember(ctx context.Context, channelID, userID string) error
}

func (s *Server) rollbackAdminCreatedUser(ctx context.Context, channelID, userID string, removeMembership bool) {
	rbCtx := context.Background()
	if removeMembership {
		if cmDel, ok := s.store.(adminMemberChannelDeleter); ok {
			_ = cmDel.DeleteChannelMember(rbCtx, channelID, userID)
		}
	}
	if uDel, ok := s.store.(adminMemberUserDeleter); ok {
		_ = uDel.DeleteUser(rbCtx, userID)
	}
}

// ValidateConversationInSpace strictly verifies that conversationID exists and belongs to BOTH
// channelID and spaceID (preventing cross-channel and same-channel cross-space mutations/dispatches).
func (s *Server) ValidateConversationInSpace(ctx context.Context, channelID, spaceID, conversationID string) error {
	db := s.socialDB()
	if db == nil {
		return store.ErrUnsupportedMode
	}
	_, _, err := conversationScope(ctx, db, channelID, spaceID, conversationID, false)
	return err
}

func conversationScope(ctx context.Context, db socialQuerier, channelID, spaceID, conversationID string, lockPG bool) (string, string, error) {
	channelID = strings.TrimSpace(channelID)
	spaceID = strings.TrimSpace(spaceID)
	conversationID = strings.TrimSpace(conversationID)
	if conversationID == "" || (channelID == "" && spaceID == "") {
		return "", "", NewHTTPError(http.StatusForbidden, "conversation_access_denied", "channel or space and conversation_id are required", nil, nil)
	}
	query := `SELECT channel_id, COALESCE(NULLIF(space_id, ''), channel_id) FROM conversations WHERE id = ?`
	if lockPG {
		query += ` FOR SHARE`
	}
	var owner, actualSpace string
	if err := db.QueryRowContext(ctx, query, conversationID).Scan(&owner, &actualSpace); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", store.ErrNotFound
		}
		return "", "", err
	}
	if (channelID != "" && owner != channelID) || (spaceID != "" && actualSpace != spaceID) {
		return "", "", NewHTTPError(http.StatusForbidden, "conversation_access_denied", "conversation does not belong to channel or space", nil, nil)
	}
	if actualSpace != owner {
		if err := validateSpaceOwnershipConn(ctx, db, owner, actualSpace); err != nil {
			return "", "", err
		}
	}
	return owner, actualSpace, nil
}

// AddCompanionToConversation adds a synced Office companion into a conversation (used by Office Bridge hooks).
// Strictly verifies (channelID, spaceID) ownership of conversationID before mutating conversation_members.
func (s *Server) AddCompanionToConversation(ctx context.Context, channelID, spaceID, conversationID, companionID string) error {
	companionID = strings.TrimSpace(companionID)
	if companionID == "" {
		return NewHTTPError(http.StatusBadRequest, "validation_error", "companion_id is required", nil, nil)
	}
	pg := s.socialDB().IsPG()
	return s.withSocialTx(ctx, func(tx socialQuerier) error {
		channel, space, err := conversationScope(ctx, tx, channelID, spaceID, conversationID, pg)
		if err != nil {
			return err
		}
		var kind string
		if err := tx.QueryRowContext(ctx, `SELECT kind FROM conversations WHERE id = ? AND channel_id = ?`, strings.TrimSpace(conversationID), channel).Scan(&kind); err != nil {
			return err
		}
		if kind != "group" && kind != "announcement" {
			return im.ErrValidation
		}
		_, err = store.InsertConversationMember(ctx, tx, pg, channel, space, store.ConversationMemberRecord{
			ConversationID: strings.TrimSpace(conversationID), MemberKind: store.ConversationCompanion,
			MemberID: companionID, Role: "companion", JoinedAt: s.clock(),
		})
		return err
	})
}

func (s *Server) ListOfficeTargets(ctx context.Context, spaceID string) ([]store.Dispatch, error) {
	companions, err := s.OfficeBridge().ListCompanions(ctx, spaceID, "", true, false)
	if err != nil {
		return nil, err
	}
	var targets []store.Dispatch
	for _, comp := range companions {
		targets = append(targets, store.Dispatch{
			AgentDispatchDto: protocol.AgentDispatchDto{Runtime: store.RuntimeOffice, TargetID: comp.CompanionID, TargetName: comp.Name},
			SpaceID:          spaceID, NodeID: comp.NodeID, Disabled: comp.Paused || !comp.SyncEnabled,
		})
	}
	return targets, nil
}

func (s *Server) DeliverCompanion(ctx context.Context, d store.Dispatch, msg protocol.MessageDto, conv protocol.ConversationDto) error {
	convKind := "group"
	if conv.Kind == protocol.ConversationKindAgentDM {
		convKind = "dm"
	} else if conv.Kind == protocol.ConversationKindAnnouncement {
		convKind = "channel"
	}
	topicID := ""
	if msg.ThreadRootID != nil {
		topicID = *msg.ThreadRootID
		convKind = "topic"
	}
	sender, _ := s.store.GetUserByID(ctx, msg.SenderID)
	senderName := sender.DisplayName
	if senderName == "" {
		if member, err := s.store.GetChannelMember(ctx, msg.ChannelID, msg.SenderID); err == nil {
			senderName = member.DisplayName
		}
	}

	_, err := s.OfficeBridge().RouteMessageToCompanion(ctx, officebridge.DispatchInput{
		ExecutionID: d.ExecutionID, ChannelID: msg.ChannelID, SpaceID: d.SpaceID, NodeID: d.NodeID,
		ConversationID: msg.ConversationID, ConversationKind: convKind, TopicID: topicID,
		CompanionID: d.TargetID, SenderUserID: msg.SenderID, SenderName: senderName,
		MessageID: msg.ID, Text: d.Prompt,
	})
	if be, ok := officebridge.AsBridgeError(err); ok {
		return &im.IMError{HTTPStatus: be.HTTPStatus, Code: be.Code, Message: be.Message}
	}
	return err
}

// --- Internal helpers ---

func decodeRawJSON(raw []byte, dst any) error {
	return decodeJSONBytes(raw, dst)
}

func decodeJSONBytes(raw []byte, dst any) error {
	return store.UnmarshalJSONString(string(raw), dst)
}

func (s *Server) revokeAllSessionsAndKick(ctx context.Context, userID string, nowMs int64) (int, int) {
	revoked := 0
	if db := s.sqlDB(); db != nil {
		if res, err := db.ExecContext(ctx, `
			UPDATE local_auth_sessions
			SET revoked_at = COALESCE(revoked_at, ?)
			WHERE user_id = ? AND revoked_at IS NULL`, nowMs, userID); err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				revoked = int(n)
			}
		}
	}
	kicked := 0
	if s.hub != nil {
		kicked = s.hub.EvictUser(userID, "admin_kick_devices")
	}
	return revoked, kicked
}

func (s *Server) buildDirectoryMembers(ctx context.Context, channelID, viewerUserID, q string, starredOnly bool, groupFilter string) ([]DirectoryMemberDTO, []string, error) {
	members, err := s.store.ListChannelMembers(ctx, channelID)
	if err != nil {
		return nil, nil, err
	}

	type prefRow struct {
		starred bool
		group   string
		note    string
	}
	prefs := make(map[string]prefRow)
	groupSet := make(map[string]struct{})
	if db := s.socialDB(); db != nil {
		rows, err := db.QueryContext(ctx, `
			SELECT target_user_id, starred, friend_group, note
			FROM directory_member_prefs WHERE owner_user_id = ?`, viewerUserID)
		if err == nil {
			for rows.Next() {
				var tid, grp, note string
				var st int
				if rows.Scan(&tid, &st, &grp, &note) == nil {
					prefs[tid] = prefRow{starred: st != 0, group: grp, note: note}
					if grp != "" {
						groupSet[grp] = struct{}{}
					}
				}
			}
			rows.Close()
		}
	}

	friendSet := make(map[string]*string)
	if fl, err := s.store.ListFriends(ctx, viewerUserID); err == nil {
		for _, f := range fl.Friends {
			friendSet[f.User.ID] = f.DMConversationID
		}
	}
	dmByPeer := make(map[string]string)
	if dms, err := s.store.ListDmConversations(ctx, viewerUserID); err == nil {
		for _, dm := range dms {
			if dm.Kind == protocol.DmKindDirect && len(dm.Members) == 2 {
				for _, m := range dm.Members {
					if m.UserID != viewerUserID {
						dmByPeer[m.UserID] = dm.ID
					}
				}
			}
		}
	}

	items := make([]DirectoryMemberDTO, 0, len(members))
	for _, m := range members {
		email := ""
		statusText := ""
		state := "active"
		if u, uErr := s.store.GetUserByID(ctx, m.UserID); uErr == nil {
			email = u.Email
			statusText = u.StatusText
			state = string(u.State)
		}
		if state == string(protocol.UserStateSuspended) {
			continue // Only active org members appear in directory
		}
		pr := prefs[m.UserID]
		if starredOnly && !pr.starred {
			continue
		}
		if groupFilter != "" && !strings.EqualFold(pr.group, groupFilter) {
			continue
		}
		if q != "" {
			haystack := strings.ToLower(m.DisplayName + " " + m.Handle + " " + email + " " + string(m.BaseRole) + " " + pr.group + " " + pr.note)
			if !strings.Contains(haystack, q) {
				continue
			}
		}
		_, isFriend := friendSet[m.UserID]
		var dmIDPtr *string
		if id, ok := dmByPeer[m.UserID]; ok {
			v := id
			dmIDPtr = &v
		} else if existing := friendSet[m.UserID]; existing != nil {
			dmIDPtr = existing
		}
		tags := m.RoleTagIDs
		if tags == nil {
			tags = []string{}
		}
		online := s.hub != nil && s.hub.IsUserOnline(channelID, m.UserID)
		items = append(items, DirectoryMemberDTO{
			UserID:           m.UserID,
			ChannelID:        m.ChannelID,
			Handle:           m.Handle,
			Email:            email,
			DisplayName:      m.DisplayName,
			AvatarURL:        m.AvatarURL,
			StatusText:       statusText,
			BaseRole:         m.BaseRole,
			RoleTagIDs:       tags,
			Status:           state,
			Online:           online,
			Starred:          pr.starred,
			FriendGroup:      pr.group,
			Note:             pr.note,
			IsFriend:         isFriend,
			DMConversationID: dmIDPtr,
			JoinedAt:         m.JoinedAt,
		})
	}

	groups := make([]string, 0, len(groupSet))
	for g := range groupSet {
		groups = append(groups, g)
	}
	sort.Strings(groups)
	return items, groups, nil
}

func (s *Server) computeInviteStatus(revokedAt *int64, expiresAt *int64, maxUses *int32, usesCount int32) string {
	if revokedAt != nil {
		return "revoked"
	}
	if expiresAt != nil && *expiresAt < s.clock() {
		return "expired"
	}
	if maxUses != nil && *maxUses > 0 && usesCount >= *maxUses {
		return "exhausted"
	}
	return "active"
}

func (s *Server) scanSocialInviteRow(ctx context.Context, row interface{ Scan(...any) error }) (SocialInviteDTO, error) {
	var dto SocialInviteDTO
	var maxUses, expiresAt, revokedAt sql.NullInt64
	var reqAppr int
	err := row.Scan(
		&dto.ID, &dto.ChannelID, &dto.SpaceID, &dto.Token, &dto.Code,
		&dto.DefaultRole, &maxUses, &dto.UsesCount, &expiresAt, &reqAppr,
		&revokedAt, &dto.Label, &dto.CreatedBy, &dto.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return SocialInviteDTO{}, store.ErrNotFound
		}
		return SocialInviteDTO{}, err
	}
	if maxUses.Valid {
		v := int32(maxUses.Int64)
		dto.MaxUses = &v
	}
	if expiresAt.Valid {
		v := expiresAt.Int64
		dto.ExpiresAt = &v
	}
	if revokedAt.Valid {
		v := revokedAt.Int64
		dto.RevokedAt = &v
	}
	dto.RequireApproval = reqAppr != 0
	dto.Status = s.computeInviteStatus(dto.RevokedAt, dto.ExpiresAt, dto.MaxUses, dto.UsesCount)
	base := strings.TrimRight(s.issuerURL, "/")
	if base != "" {
		dto.InviteURL = base + "/?invite=" + dto.Token
	} else {
		dto.InviteURL = "/?invite=" + dto.Token
	}
	if sp, spErr := s.getSpaceDTO(ctx, dto.ChannelID, dto.SpaceID); spErr == nil {
		dto.SpaceName = sp.Name
	} else if ch, cErr := s.store.GetChannel(ctx, dto.ChannelID); cErr == nil {
		dto.SpaceName = ch.Name
	}
	if mem, mErr := s.store.GetChannelMember(ctx, dto.ChannelID, dto.CreatedBy); mErr == nil {
		dto.CreatedByName = mem.DisplayName
	}
	dto.Redemptions = s.listInviteRedemptions(ctx, dto.ID)
	return dto, nil
}

func (s *Server) listInviteRedemptions(ctx context.Context, inviteID string) []InviteRedemptionDTO {
	out := []InviteRedemptionDTO{}
	db := s.socialDB()
	if db == nil {
		return out
	}
	rows, err := db.QueryContext(ctx, `
		SELECT id, invite_id, channel_id, user_id, user_handle, user_display_name, status, admission_id, redeemed_at
		FROM invite_redemptions WHERE invite_id = ? ORDER BY redeemed_at DESC`, inviteID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var r InviteRedemptionDTO
		var admID sql.NullString
		if rows.Scan(&r.ID, &r.InviteID, &r.ChannelID, &r.UserID, &r.UserHandle, &r.UserDisplayName, &r.Status, &admID, &r.RedeemedAt) == nil {
			if admID.Valid {
				v := admID.String
				r.AdmissionID = &v
			}
			out = append(out, r)
		}
	}
	return out
}

func (s *Server) getSocialInviteDTO(ctx context.Context, inviteID string) (SocialInviteDTO, error) {
	db := s.socialDB()
	if db == nil {
		return SocialInviteDTO{}, store.ErrNotFound
	}
	row := db.QueryRowContext(ctx, `
		SELECT id, channel_id, space_id, token, code, default_role, max_uses, uses_count,
		       expires_at, require_approval, revoked_at, label, created_by, created_at
		FROM invites WHERE id = ?`, inviteID)
	return s.scanSocialInviteRow(ctx, row)
}

func (s *Server) lookupInviteByCodeOrToken(ctx context.Context, codeOrToken string) (SocialInviteDTO, error) {
	db := s.socialDB()
	if db == nil {
		return SocialInviteDTO{}, store.ErrNotFound
	}
	row := db.QueryRowContext(ctx, `
		SELECT id, channel_id, space_id, token, code, default_role, max_uses, uses_count,
		       expires_at, require_approval, revoked_at, label, created_by, created_at
		FROM invites WHERE code = ? OR token = ? LIMIT 1`, codeOrToken, codeOrToken)
	return s.scanSocialInviteRow(ctx, row)
}

func (s *Server) listSocialInvites(ctx context.Context, channelID, spaceFilter string) ([]SocialInviteDTO, error) {
	db := s.socialDB()
	if db == nil {
		return []SocialInviteDTO{}, nil
	}
	var rows *sql.Rows
	var err error
	if spaceFilter != "" {
		rows, err = db.QueryContext(ctx, `
			SELECT id, channel_id, space_id, token, code, default_role, max_uses, uses_count,
			       expires_at, require_approval, revoked_at, label, created_by, created_at
			FROM invites WHERE channel_id = ? AND space_id = ? ORDER BY created_at DESC`, channelID, spaceFilter)
	} else {
		rows, err = db.QueryContext(ctx, `
			SELECT id, channel_id, space_id, token, code, default_role, max_uses, uses_count,
			       expires_at, require_approval, revoked_at, label, created_by, created_at
			FROM invites WHERE channel_id = ? ORDER BY created_at DESC`, channelID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	// Collect IDs first to avoid SQLite nested queries on same connection
	var ids []string
	for rows.Next() {
		var id, cid, sid, tok, code, role, label, cby string
		var maxUses, exp, rev sql.NullInt64
		var uses int32
		var reqAppr int
		var cat int64
		if err := rows.Scan(&id, &cid, &sid, &tok, &code, &role, &maxUses, &uses, &exp, &reqAppr, &rev, &label, &cby, &cat); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()

	out := make([]SocialInviteDTO, 0, len(ids))
	for _, id := range ids {
		dto, err := s.getSocialInviteDTO(ctx, id)
		if err == nil {
			out = append(out, dto)
		}
	}
	return out, nil
}

func (s *Server) handleInviteRedeemForAuthedUser(w http.ResponseWriter, r *http.Request, codeOrToken string, p auth.Principal, note string) {
	ctx := r.Context()
	inv, err := s.lookupInviteByCodeOrToken(ctx, codeOrToken)
	if err != nil {
		WriteProblem(w, http.StatusNotFound, "invite_not_found", "invite not found", GetRequestID(ctx), nil)
		return
	}
	if inv.Status != "active" {
		WriteProblem(w, http.StatusGone, "invite_"+inv.Status, "invite is "+inv.Status, GetRequestID(ctx), nil)
		return
	}
	db := s.socialDB()
	nowMs := s.clock()

	if banned, reason := s.isUserBannedFromChannel(ctx, inv.ChannelID, p.UserID); banned {
		msg := "you are banned from this channel"
		if reason != "" {
			msg += ": " + reason
		}
		WriteProblem(w, http.StatusForbidden, "member_banned", msg, GetRequestID(ctx), nil)
		return
	}

	// Check if already a member
	if mem, mErr := s.store.GetChannelMember(ctx, inv.ChannelID, p.UserID); mErr == nil {
		ch, _ := s.store.GetChannel(ctx, inv.ChannelID)
		scopedConvID, pendingConv := s.handleConversationInviteScopeOnRedeem(ctx, inv.ChannelID, inv.ID, p.UserID, note, inv.RequireApproval)
		WriteJSON(w, http.StatusOK, map[string]any{
			"status":           "joined",
			"pending_approval": pendingConv,
			"member":           mem.ToDto(),
			"channel":          ch.ToDto(),
			"space_id":         inv.SpaceID,
			"conversation_id":  scopedConvID,
		})
		return
	}

	uRec, err := s.store.GetUserByID(ctx, p.UserID)
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}

	if inv.RequireApproval {
		admID := protocol.NewID("adm_")
		codeCopy := inv.Code
		invIDCopy := inv.ID
		if _, err := db.ExecContext(ctx, `
			INSERT INTO member_admissions (
				id, channel_id, space_id, user_id, handle, email, display_name,
				invite_id, invite_code, requested_role, note, status, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?)`,
			admID, inv.ChannelID, inv.SpaceID, uRec.ID, uRec.Handle, uRec.Email, uRec.DisplayName,
			invIDCopy, codeCopy, inv.DefaultRole, note, nowMs,
		); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		_, _ = db.ExecContext(ctx, `
			INSERT INTO invite_redemptions (
				id, invite_id, channel_id, user_id, user_handle, user_display_name, status, admission_id, redeemed_at
			) VALUES (?, ?, ?, ?, ?, ?, 'pending_approval', ?, ?)`,
			protocol.NewID("ird_"), inv.ID, inv.ChannelID, uRec.ID, uRec.Handle, uRec.DisplayName, admID, nowMs,
		)
		_, _ = db.ExecContext(ctx, `UPDATE invites SET uses_count = uses_count + 1 WHERE id = ?`, inv.ID)
		WriteJSON(w, http.StatusAccepted, map[string]any{
			"status":           "pending_approval",
			"pending_approval": true,
			"space_id":         inv.SpaceID,
			"admission": AdmissionDTO{
				ID:            admID,
				ChannelID:     inv.ChannelID,
				SpaceID:       inv.SpaceID,
				UserID:        uRec.ID,
				Handle:        uRec.Handle,
				Email:         uRec.Email,
				DisplayName:   uRec.DisplayName,
				InviteID:      &invIDCopy,
				InviteCode:    &codeCopy,
				RequestedRole: inv.DefaultRole,
				Note:          note,
				Status:        "pending",
				CreatedAt:     nowMs,
			},
		})
		return
	}

	pol, _ := s.effectivePolicy(ctx, inv.ChannelID)
	maxMembers := pol.MaxMembers
	if maxMembers <= 0 {
		maxMembers = 500
	}
	mem, ch, err := s.store.JoinChannelWithQuotaCheck(ctx, inv.ChannelID, "", store.ChannelMemberRecord{
		ChannelID:   inv.ChannelID,
		UserID:      uRec.ID,
		Handle:      uRec.Handle,
		DisplayName: uRec.DisplayName,
		AvatarURL:   uRec.AvatarURL,
		BaseRole:    protocol.BaseRole(inv.DefaultRole),
		RoleTagIDs:  []string{},
		JoinedAt:    nowMs,
		UpdatedAt:   nowMs,
	}, maxMembers, nowMs)
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	_, _ = db.ExecContext(ctx, `
		INSERT INTO invite_redemptions (
			id, invite_id, channel_id, user_id, user_handle, user_display_name, status, redeemed_at
		) VALUES (?, ?, ?, ?, ?, ?, 'joined', ?)`,
		protocol.NewID("ird_"), inv.ID, inv.ChannelID, uRec.ID, uRec.Handle, uRec.DisplayName, nowMs,
	)
	_, _ = db.ExecContext(ctx, `UPDATE invites SET uses_count = uses_count + 1 WHERE id = ?`, inv.ID)
	scopedConvID, _ := s.handleConversationInviteScopeOnRedeem(ctx, inv.ChannelID, inv.ID, uRec.ID, note, false)
	s.applyChannelWelcomeOnJoin(ctx, inv.ChannelID, uRec.ID)

	WriteJSON(w, http.StatusOK, map[string]any{
		"status":           "joined",
		"pending_approval": false,
		"member":           mem.ToDto(),
		"channel":          ch.ToDto(),
		"space_id":         inv.SpaceID,
		"conversation_id":  scopedConvID,
	})
}

func (s *Server) handleInviteRedeemForNewUser(
	w http.ResponseWriter,
	r *http.Request,
	codeOrToken string,
	req protocol.RegisterRequest,
	note string,
	deviceID, deviceName string,
	clientKind protocol.ClientKind,
) {
	ctx := r.Context()
	inv, err := s.lookupInviteByCodeOrToken(ctx, codeOrToken)
	if err != nil {
		WriteProblem(w, http.StatusNotFound, "invite_not_found", "invite not found", GetRequestID(ctx), nil)
		return
	}
	if inv.Status != "active" {
		WriteProblem(w, http.StatusGone, "invite_"+inv.Status, "invite is "+inv.Status, GetRequestID(ctx), nil)
		return
	}

	if inv.RequireApproval {
		codeCopy := inv.Code
		s.createPendingRegistration(w, r, req, inv.SpaceID, inv.ID, &codeCopy, inv.DefaultRole, note)
		return
	}

	handle := strings.TrimSpace(req.Handle)
	if err := auth.ValidateHandle(handle); err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	email, err := auth.NormalizeAndValidateEmail(req.Email)
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	if err := auth.ValidatePassword(req.Password); err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		displayName = handle
	}
	pwHash, err := auth.HashPassword(req.Password)
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	nowMs := s.clock()
	createdUser, err := s.store.CreateUser(ctx, store.UserRecord{
		ID:            protocol.NewID(protocol.IdPrefixUser),
		Handle:        handle,
		Email:         email,
		EmailVerified: false,
		PasswordHash:  pwHash,
		DisplayName:   displayName,
		State:         protocol.UserStateActive,
		CreatedAt:     nowMs,
		UpdatedAt:     nowMs,
	})
	if err != nil {
		if errors.Is(err, store.ErrDuplicate) || errors.Is(err, store.ErrConflict) {
			WriteProblemDetails(w, r, auth.ErrDuplicateUser)
			return
		}
		WriteProblemDetails(w, r, err)
		return
	}

	pol, _ := s.effectivePolicy(ctx, inv.ChannelID)
	maxMembers := pol.MaxMembers
	if maxMembers <= 0 {
		maxMembers = 500
	}
	mem, ch, err := s.store.JoinChannelWithQuotaCheck(ctx, inv.ChannelID, "", store.ChannelMemberRecord{
		ChannelID:   inv.ChannelID,
		UserID:      createdUser.ID,
		Handle:      createdUser.Handle,
		DisplayName: createdUser.DisplayName,
		AvatarURL:   createdUser.AvatarURL,
		BaseRole:    protocol.BaseRole(inv.DefaultRole),
		RoleTagIDs:  []string{},
		JoinedAt:    nowMs,
		UpdatedAt:   nowMs,
	}, maxMembers, nowMs)
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}

	if db := s.socialDB(); db != nil {
		_, _ = db.ExecContext(ctx, `
			INSERT INTO invite_redemptions (
				id, invite_id, channel_id, user_id, user_handle, user_display_name, status, redeemed_at
			) VALUES (?, ?, ?, ?, ?, ?, 'joined', ?)`,
			protocol.NewID("ird_"), inv.ID, inv.ChannelID, createdUser.ID, createdUser.Handle, createdUser.DisplayName, nowMs,
		)
		_, _ = db.ExecContext(ctx, `UPDATE invites SET uses_count = uses_count + 1 WHERE id = ?`, inv.ID)
	}

	authResp, err := s.builtInAuth.IssueSessionForUser(ctx, createdUser, deviceID, deviceName, clientKind, inv.ChannelID)
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}

	WriteJSON(w, http.StatusCreated, map[string]any{
		"status":           "joined",
		"pending_approval": false,
		"access_token":     authResp.AccessToken,
		"refresh_token":    authResp.RefreshToken,
		"expires_in":       authResp.ExpiresIn,
		"user":             authResp.User,
		"member":           mem.ToDto(),
		"channel":          ch.ToDto(),
		"space_id":         inv.SpaceID,
	})
}

func (s *Server) listSpaces(ctx context.Context, channelID string, includeArchived bool) ([]SpaceDTO, error) {
	_, _ = s.ensureDefaultSpace(ctx, channelID)
	db := s.socialDB()
	if db == nil {
		return []SpaceDTO{}, nil
	}
	query := `SELECT id, channel_id, name, description, icon, owner_user_id, archived, archived_at, created_at, updated_at
		FROM spaces WHERE channel_id = ?`
	if !includeArchived {
		query += ` AND archived = 0`
	}
	query += ` ORDER BY created_at ASC`
	rows, err := db.QueryContext(ctx, query, channelID)
	if err != nil {
		return nil, err
	}
	var out []SpaceDTO
	for rows.Next() {
		var sp SpaceDTO
		var archived int
		var archivedAt sql.NullInt64
		if err := rows.Scan(&sp.ID, &sp.ChannelID, &sp.Name, &sp.Description, &sp.Icon, &sp.OwnerUserID, &archived, &archivedAt, &sp.CreatedAt, &sp.UpdatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		sp.Archived = archived != 0
		if archivedAt.Valid {
			v := archivedAt.Int64
			sp.ArchivedAt = &v
		}
		out = append(out, sp)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	memberCnt, _ := s.store.CountChannelMembers(ctx, channelID)
	for i := range out {
		out[i].MemberCount = int(memberCnt)
		if mem, mErr := s.store.GetChannelMember(ctx, channelID, out[i].OwnerUserID); mErr == nil {
			out[i].OwnerName = mem.DisplayName
		}
		var convCnt int
		if out[i].ID == channelID {
			_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM conversations WHERE channel_id = ? AND (space_id = '' OR space_id = ?)`, channelID, out[i].ID).Scan(&convCnt)
		} else {
			_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM conversations WHERE channel_id = ? AND space_id = ?`, channelID, out[i].ID).Scan(&convCnt)
		}
		out[i].ConversationCount = convCnt
	}
	if out == nil {
		out = []SpaceDTO{}
	}
	return out, nil
}

func (s *Server) getSpaceDTO(ctx context.Context, channelID, spaceID string) (SpaceDTO, error) {
	_, _ = s.ensureDefaultSpace(ctx, channelID)
	db := s.socialDB()
	if db == nil {
		return SpaceDTO{}, store.ErrNotFound
	}
	var sp SpaceDTO
	var archived int
	var archivedAt sql.NullInt64
	err := db.QueryRowContext(ctx, `
		SELECT id, channel_id, name, description, icon, owner_user_id, archived, archived_at, created_at, updated_at
		FROM spaces WHERE id = ? AND channel_id = ?`, spaceID, channelID,
	).Scan(&sp.ID, &sp.ChannelID, &sp.Name, &sp.Description, &sp.Icon, &sp.OwnerUserID, &archived, &archivedAt, &sp.CreatedAt, &sp.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return SpaceDTO{}, store.ErrNotFound
		}
		return SpaceDTO{}, err
	}
	sp.Archived = archived != 0
	if archivedAt.Valid {
		v := archivedAt.Int64
		sp.ArchivedAt = &v
	}
	memberCnt, _ := s.store.CountChannelMembers(ctx, channelID)
	sp.MemberCount = int(memberCnt)
	if mem, mErr := s.store.GetChannelMember(ctx, channelID, sp.OwnerUserID); mErr == nil {
		sp.OwnerName = mem.DisplayName
	}
	var convCnt int
	if sp.ID == channelID {
		_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM conversations WHERE channel_id = ? AND (space_id = '' OR space_id = ?)`, channelID, sp.ID).Scan(&convCnt)
	} else {
		_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM conversations WHERE channel_id = ? AND space_id = ?`, channelID, sp.ID).Scan(&convCnt)
	}
	sp.ConversationCount = convCnt
	return sp, nil
}

func (s *Server) enrichConversationItems(ctx context.Context, channelID string, items []protocol.ConversationDto, spaceFilter string) []ConversationListItemDTO {
	type convMeta struct {
		spaceID             string
		topic               string
		description         string
		allowedCompanionIDs []string
		companionPolicy     string
		archived            bool
	}
	metaByID := make(map[string]convMeta, len(items))
	if db := s.socialDB(); db != nil {
		rows, err := db.QueryContext(ctx, `
			SELECT id, space_id, topic, description, allowed_companion_ids_json, companion_policy, archived
			FROM conversations WHERE channel_id = ?`, channelID)
		if err == nil {
			for rows.Next() {
				var id, spID, topic, desc, allowedJSON, cp string
				var archived int
				if rows.Scan(&id, &spID, &topic, &desc, &allowedJSON, &cp, &archived) == nil {
					var allowed []string
					_ = store.UnmarshalJSONString(allowedJSON, &allowed)
					if allowed == nil {
						allowed = []string{}
					}
					if spID == "" {
						spID = channelID
					}
					if cp == "" {
						cp = "all"
					}
					metaByID[id] = convMeta{
						spaceID:             spID,
						topic:               topic,
						description:         desc,
						allowedCompanionIDs: allowed,
						companionPolicy:     cp,
						archived:            archived != 0,
					}
				}
			}
			rows.Close()
		}
	}

	out := make([]ConversationListItemDTO, 0, len(items))
	for _, base := range items {
		m, ok := metaByID[base.ID]
		if !ok {
			m = convMeta{
				spaceID:             channelID,
				allowedCompanionIDs: []string{},
				companionPolicy:     "all",
			}
		}
		if spaceFilter != "" && m.spaceID != spaceFilter {
			continue
		}
		out = append(out, ConversationListItemDTO{
			ConversationDto:     base,
			SpaceID:             m.spaceID,
			Topic:               m.topic,
			Description:         m.description,
			AllowedCompanionIDs: m.allowedCompanionIDs,
			CompanionPolicy:     m.companionPolicy,
			Archived:            m.archived,
		})
	}
	return out
}

func (s *Server) getConversationDetail(ctx context.Context, channelID, convID, userID string) (ConversationDetailDTO, error) {
	base, err := s.store.GetConversation(ctx, channelID, convID, userID)
	if err != nil {
		return ConversationDetailDTO{}, err
	}
	canRead, err := s.imSvc.CanReadConversation(ctx, channelID, userID, base)
	if err != nil {
		return ConversationDetailDTO{}, err
	}
	if !canRead {
		return ConversationDetailDTO{}, im.ErrForbidden
	}
	db := s.socialDB()
	if db == nil {
		return ConversationDetailDTO{}, store.ErrUnsupportedMode
	}
	detail := ConversationDetailDTO{ConversationDto: base}
	var allowedJSON string
	var archived int
	err = db.QueryRowContext(ctx, `
		SELECT COALESCE(NULLIF(space_id, ''), channel_id), topic, description,
		       allowed_companion_ids_json, COALESCE(NULLIF(companion_policy, ''), 'all'), archived
		FROM conversations WHERE id = ? AND channel_id = ?`, convID, channelID,
	).Scan(&detail.SpaceID, &detail.Topic, &detail.Description, &allowedJSON, &detail.CompanionPolicy, &archived)
	if err != nil {
		return ConversationDetailDTO{}, err
	}
	detail.Archived = archived != 0
	if err := store.UnmarshalJSONString(allowedJSON, &detail.AllowedCompanionIDs); err != nil {
		return ConversationDetailDTO{}, err
	}
	if detail.AllowedCompanionIDs == nil {
		detail.AllowedCompanionIDs = []string{}
	}
	detail.Members, err = conversationMemberRows(ctx, db, convID)
	if err != nil {
		return ConversationDetailDTO{}, err
	}
	s.enrichConversationMembers(ctx, channelID, detail.SpaceID, detail.Members)
	return detail, nil
}

func (s *Server) notifyConversationMembers(channelID, convID, removedUser string) {
	if s.hub == nil {
		return
	}
	if removedUser != "" {
		// The removed user may no longer be in the conversation audience.
		s.hub.SendToUserInChannel(channelID, removedUser, "", protocol.WireChannelSignal, "conversation.membership_removed", map[string]string{
			"channel_id": channelID, "conversation_id": convID, "user_id": removedUser,
		})
	}
	s.hub.BroadcastConversationSignal(channelID, convID, "conversation.members_changed", map[string]string{
		"channel_id": channelID, "conversation_id": convID,
	})
}

// Revoking a guest grant retains personal cursors, not a current roster entry.
// c = conversation, u = channel membership, m = conversation membership.
const currentGroupUser = `(u.base_role <> 'guest' OR (u.base_role = 'guest' AND ` + store.GroupTarget + ` AND EXISTS (
	SELECT 1 FROM permission_grants p WHERE p.channel_id = c.channel_id
	AND p.subject_kind = 'user' AND p.subject_id = m.member_id
	AND p.resource_kind = 'conversation' AND p.resource_id = c.id)))`

func conversationMemberRows(ctx context.Context, db socialQuerier, convID string) ([]ConversationMemberDetailDTO, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT m.conversation_id, m.member_kind, m.member_id,
		       CASE WHEN u.base_role = 'guest' THEN 'guest' ELSE m.role END, m.joined_at,
		       COALESCE(u.handle, a.handle, ''), COALESCE(u.display_name, a.display_name, ''), COALESCE(u.avatar_url, '')
		FROM conversation_members m JOIN conversations c ON c.id = m.conversation_id
		LEFT JOIN channel_members u ON m.member_kind = 'user' AND u.channel_id = c.channel_id AND u.user_id = m.member_id
		LEFT JOIN agent_profiles a ON m.member_kind = 'agent' AND a.channel_id = c.channel_id AND a.id = m.member_id
		WHERE m.conversation_id = ? AND (m.member_kind <> 'user' OR `+currentGroupUser+`)
		ORDER BY m.joined_at, m.member_kind, m.member_id`, convID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ConversationMemberDetailDTO{}
	for rows.Next() {
		var m ConversationMemberDetailDTO
		if err := rows.Scan(&m.ConversationID, &m.MemberKind, &m.MemberID, &m.Role, &m.JoinedAt, &m.Handle, &m.DisplayName, &m.AvatarURL); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Server) enrichConversationMembers(ctx context.Context, channelID, spaceID string, out []ConversationMemberDetailDTO) {
	var companionsByID map[string]officebridge.SyncedCompanionDto
	if ob := s.OfficeBridge(); ob != nil {
		hasComp := false
		for _, m := range out {
			if m.MemberKind == "companion" {
				hasComp = true
				break
			}
		}
		if hasComp {
			if comps, err := ob.ListCompanionsForChannel(ctx, channelID, spaceID, "", true, true); err == nil {
				companionsByID = make(map[string]officebridge.SyncedCompanionDto, len(comps))
				for _, c := range comps {
					companionsByID[c.CompanionID] = c
				}
			}
		}
	}

	for i := range out {
		switch out[i].MemberKind {
		case "user":
			out[i].Online = s.hub != nil && s.hub.IsUserOnline(channelID, out[i].MemberID)
		case "companion":
			if c, ok := companionsByID[out[i].MemberID]; ok {
				out[i].DisplayName = c.Name
				out[i].AvatarURL = c.Avatar
				out[i].Online = c.Online
			}
		}
	}
}

func (s *Server) listAdminConversations(ctx context.Context, channelID string) ([]AdminConversationDTO, error) {
	out := []AdminConversationDTO{}
	db := s.socialDB()
	if db == nil {
		return out, nil
	}
	rows, err := db.QueryContext(ctx, `
		SELECT id, channel_id, space_id, kind, title, COALESCE(avatar_url, ''), topic, description, visibility,
		       allowed_companion_ids_json, companion_policy, archived,
		       last_seq, last_message_at, created_by, created_at, updated_at,
		       (SELECT COUNT(*) FROM conversation_members m
		        JOIN channel_members u ON u.channel_id = c.channel_id AND u.user_id = m.member_id
		        WHERE m.conversation_id = c.id AND m.member_kind = 'user' AND `+currentGroupUser+`),
		       (SELECT COUNT(*) FROM conversation_members m
		        WHERE m.conversation_id = c.id AND m.member_kind IN ('companion','agent'))
		FROM conversations c WHERE channel_id = ? AND `+store.GroupTarget+` ORDER BY last_message_at DESC, created_at ASC`, channelID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var item AdminConversationDTO
		var allowedJSON string
		var archived int
		var lastMsgAt int64
		if err := rows.Scan(
			&item.ID, &item.ChannelID, &item.SpaceID, &item.Kind, &item.Title, &item.AvatarURL, &item.Topic, &item.Description, &item.Visibility,
			&allowedJSON, &item.CompanionPolicy, &archived,
			&item.LastSeq, &lastMsgAt, &item.CreatedBy, &item.CreatedAt, &item.UpdatedAt,
			&item.MemberCount, &item.CompanionCount,
		); err != nil {
			rows.Close()
			return nil, err
		}
		if item.SpaceID == "" {
			item.SpaceID = channelID
		}
		if item.CompanionPolicy == "" {
			item.CompanionPolicy = "all"
		}
		item.Archived = archived != 0
		if lastMsgAt > 0 {
			v := lastMsgAt
			item.LastMessageAt = &v
		}
		_ = store.UnmarshalJSONString(allowedJSON, &item.AllowedCompanionIDs)
		if item.AllowedCompanionIDs == nil {
			item.AllowedCompanionIDs = []string{}
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	return out, nil
}

func (s *Server) listAdminMembers(ctx context.Context, channelID, q, statusFilter, roleFilter string) ([]AdminMemberDTO, error) {
	members, err := s.store.ListChannelMembers(ctx, channelID)
	if err != nil {
		return nil, err
	}
	out := make([]AdminMemberDTO, 0, len(members))
	for _, m := range members {
		dto := s.enrichAdminMember(ctx, m)
		if statusFilter != "" && statusFilter != "all" && dto.Status != statusFilter {
			continue
		}
		if roleFilter != "" && roleFilter != "all" && string(dto.BaseRole) != roleFilter {
			continue
		}
		if q != "" {
			hay := strings.ToLower(dto.DisplayName + " " + dto.Handle + " " + dto.Email + " " + string(dto.BaseRole))
			if !strings.Contains(hay, q) {
				continue
			}
		}
		out = append(out, dto)
	}
	return out, nil
}

func (s *Server) getAdminMember(ctx context.Context, channelID, userID string) (AdminMemberDTO, error) {
	m, err := s.store.GetChannelMember(ctx, channelID, userID)
	if err != nil {
		return AdminMemberDTO{}, err
	}
	return s.enrichAdminMember(ctx, m), nil
}

func (s *Server) enrichAdminMember(ctx context.Context, m store.ChannelMemberRecord) AdminMemberDTO {
	tags := m.RoleTagIDs
	if tags == nil {
		tags = []string{}
	}
	email := ""
	status := "active"
	if u, err := s.store.GetUserByID(ctx, m.UserID); err == nil {
		email = u.Email
		status = string(u.State)
	}
	activeSess := 0
	if db := s.socialDB(); db != nil {
		_ = db.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM `+db.SessionsTable()+`
			WHERE user_id = ? AND revoked_at IS NULL AND expires_at > ?`, m.UserID, s.clock()).Scan(&activeSess)
	}
	return AdminMemberDTO{
		ChannelID:      m.ChannelID,
		UserID:         m.UserID,
		Handle:         m.Handle,
		Email:          email,
		DisplayName:    m.DisplayName,
		AvatarURL:      m.AvatarURL,
		BaseRole:       m.BaseRole,
		RoleTagIDs:     tags,
		Status:         status,
		Online:         s.hub != nil && s.hub.IsUserOnline(m.ChannelID, m.UserID),
		ActiveSessions: activeSess,
		JoinedAt:       m.JoinedAt,
		UpdatedAt:      m.UpdatedAt,
	}
}

func (s *Server) listAdmissions(ctx context.Context, channelID, statusFilter string) ([]AdmissionDTO, error) {
	out := []AdmissionDTO{}
	db := s.socialDB()
	if db == nil {
		return out, nil
	}
	query := `
		SELECT id, channel_id, space_id, user_id, handle, email, display_name,
		       invite_id, invite_code, requested_role, note, status, decided_by, decision_reason, decided_at, created_at
		FROM member_admissions WHERE channel_id = ?`
	args := []any{channelID}
	if statusFilter != "" && statusFilter != "all" {
		query += ` AND status = ?`
		args = append(args, statusFilter)
	}
	query += ` ORDER BY created_at DESC`

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		adm, err := scanAdmissionRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, adm)
	}
	return out, rows.Err()
}

func scanAdmissionRow(row interface{ Scan(...any) error }) (AdmissionDTO, error) {
	var adm AdmissionDTO
	var invID, invCode, decidedBy, reason sql.NullString
	var decidedAt sql.NullInt64
	err := row.Scan(
		&adm.ID, &adm.ChannelID, &adm.SpaceID, &adm.UserID, &adm.Handle, &adm.Email, &adm.DisplayName,
		&invID, &invCode, &adm.RequestedRole, &adm.Note, &adm.Status, &decidedBy, &reason, &decidedAt, &adm.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return AdmissionDTO{}, store.ErrNotFound
		}
		return AdmissionDTO{}, err
	}
	if invID.Valid {
		v := invID.String
		adm.InviteID = &v
	}
	if invCode.Valid {
		v := invCode.String
		adm.InviteCode = &v
	}
	if decidedBy.Valid {
		v := decidedBy.String
		adm.DecidedBy = &v
	}
	if reason.Valid {
		v := reason.String
		adm.DecisionReason = &v
	}
	if decidedAt.Valid {
		v := decidedAt.Int64
		adm.DecidedAt = &v
	}
	return adm, nil
}

func (s *Server) decideAdmission(ctx context.Context, channelID, admID, actorUserID string, approve bool, overrideRole, reason string) (AdmissionDTO, error) {
	db := s.socialDB()
	if db == nil {
		return AdmissionDTO{}, NewHTTPError(http.StatusNotImplemented, "not_implemented", "admissions require SQL store", nil, nil)
	}
	row := db.QueryRowContext(ctx, `
		SELECT id, channel_id, space_id, user_id, handle, email, display_name,
		       invite_id, invite_code, requested_role, note, status, decided_by, decision_reason, decided_at, created_at
		FROM member_admissions WHERE id = ? AND channel_id = ?`, admID, channelID)
	adm, err := scanAdmissionRow(row)
	if err != nil {
		return AdmissionDTO{}, err
	}
	if adm.Status != "pending" {
		return AdmissionDTO{}, NewHTTPError(http.StatusConflict, "admission_already_decided", "admission has already been "+adm.Status, nil, nil)
	}

	nowMs := s.clock()
	newStatus := "rejected"
	if approve {
		newStatus = "approved"
		role := adm.RequestedRole
		if overrideRole != "" && isValidInviteRole(overrideRole) {
			role = overrideRole
		}
		if role == "" {
			role = "member"
		}
		if _, err := db.ExecContext(ctx, `UPDATE `+db.UsersTable()+` SET state = 'active', updated_at = ? WHERE id = ?`, nowMs, adm.UserID); err != nil {
			return AdmissionDTO{}, err
		}
		pol, _ := s.effectivePolicy(ctx, channelID)
		maxMembers := pol.MaxMembers
		if maxMembers <= 0 {
			maxMembers = 500
		}
		_, _, err = s.store.JoinChannelWithQuotaCheck(ctx, channelID, "", store.ChannelMemberRecord{
			ChannelID:   channelID,
			UserID:      adm.UserID,
			Handle:      adm.Handle,
			DisplayName: adm.DisplayName,
			BaseRole:    protocol.BaseRole(role),
			RoleTagIDs:  []string{},
			JoinedAt:    nowMs,
			UpdatedAt:   nowMs,
		}, maxMembers, nowMs)
		if err != nil {
			return AdmissionDTO{}, err
		}
		adm.RequestedRole = role
	}

	var reasonPtr *string
	if reason != "" {
		reasonPtr = &reason
	}
	if _, err := db.ExecContext(ctx, `
		UPDATE member_admissions
		SET status = ?, requested_role = ?, decided_by = ?, decision_reason = ?, decided_at = ?
		WHERE id = ?`,
		newStatus, adm.RequestedRole, actorUserID, reasonPtr, nowMs, admID,
	); err != nil {
		return AdmissionDTO{}, err
	}
	_, _ = db.ExecContext(ctx, `UPDATE invite_redemptions SET status = ? WHERE admission_id = ?`, newStatus, admID)

	adm.Status = newStatus
	adm.DecidedBy = &actorUserID
	adm.DecisionReason = reasonPtr
	adm.DecidedAt = &nowMs
	return adm, nil
}
