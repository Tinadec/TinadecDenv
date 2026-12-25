package pgstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// --- AuthStore ---

func (s *PGStore) CreateUser(ctx context.Context, user store.UserRecord) (store.UserRecord, error) {
	if user.State == "" {
		user.State = protocol.UserStateActive
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO users (
			id, handle, email, email_verified, password_hash,
			display_name, avatar_url, status_text, state, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		user.ID, user.Handle, user.Email, user.EmailVerified, user.PasswordHash,
		user.DisplayName, user.AvatarURL, user.StatusText, string(user.State),
		user.CreatedAt, user.UpdatedAt,
	)
	if err != nil {
		return store.UserRecord{}, mapPGErr(err)
	}
	return user, nil
}

func scanPGUser(row pgx.Row) (store.UserRecord, error) {
	var u store.UserRecord
	var state string
	err := row.Scan(
		&u.ID, &u.Handle, &u.Email, &u.EmailVerified, &u.PasswordHash,
		&u.DisplayName, &u.AvatarURL, &u.StatusText, &state, &u.CreatedAt, &u.UpdatedAt,
	)
	if err != nil {
		return store.UserRecord{}, mapPGErr(err)
	}
	u.State = protocol.UserState(state)
	return u, nil
}

func (s *PGStore) GetUserByID(ctx context.Context, userID string) (store.UserRecord, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT id, handle, email, email_verified, password_hash,
		       display_name, avatar_url, status_text, state, created_at, updated_at
		FROM users WHERE id = $1`, userID)
	return scanPGUser(row)
}

func (s *PGStore) GetUserByIdentifier(ctx context.Context, identifier string) (store.UserRecord, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT id, handle, email, email_verified, password_hash,
		       display_name, avatar_url, status_text, state, created_at, updated_at
		FROM users
		WHERE LOWER(handle) = LOWER($1) OR LOWER(email) = LOWER($1)
		LIMIT 1`, identifier)
	return scanPGUser(row)
}

func (s *PGStore) UpdateUserProfile(ctx context.Context, userID string, patch store.UserProfilePatch, now int64) (store.UserRecord, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return store.UserRecord{}, mapPGErr(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	cur, err := scanPGUser(tx.QueryRow(ctx, `
		SELECT id, handle, email, email_verified, password_hash,
		       display_name, avatar_url, status_text, state, created_at, updated_at
		FROM users WHERE id = $1 FOR UPDATE`, userID))
	if err != nil {
		return store.UserRecord{}, err
	}
	if patch.DisplayName != nil {
		cur.DisplayName = *patch.DisplayName
	}
	if patch.AvatarURL != nil {
		cur.AvatarURL = *patch.AvatarURL
	}
	if patch.StatusText != nil {
		cur.StatusText = *patch.StatusText
	}
	cur.UpdatedAt = now

	if _, err := tx.Exec(ctx, `
		UPDATE users
		SET display_name = $1, avatar_url = $2, status_text = $3, updated_at = $4
		WHERE id = $5`,
		cur.DisplayName, cur.AvatarURL, cur.StatusText, cur.UpdatedAt, userID,
	); err != nil {
		return store.UserRecord{}, mapPGErr(err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE channel_members
		SET display_name = $1, avatar_url = $2, updated_at = $3
		WHERE user_id = $4`,
		cur.DisplayName, cur.AvatarURL, cur.UpdatedAt, userID,
	); err != nil {
		return store.UserRecord{}, mapPGErr(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return store.UserRecord{}, mapPGErr(err)
	}
	return cur, nil
}

func (s *PGStore) UpsertSSOIdentity(ctx context.Context, identity store.SSOIdentityRecord, newUser store.UserRecord) (store.UserRecord, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return store.UserRecord{}, mapPGErr(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var existingUserID string
	err = tx.QueryRow(ctx, `
		SELECT user_id FROM user_sso_identities WHERE provider = $1 AND subject = $2 AND issuer = $3`,
		identity.Provider, identity.Subject, identity.Issuer,
	).Scan(&existingUserID)
	if err == nil {
		u, uErr := scanPGUser(tx.QueryRow(ctx, `
			SELECT id, handle, email, email_verified, password_hash,
			       display_name, avatar_url, status_text, state, created_at, updated_at
			FROM users WHERE id = $1`, existingUserID))
		if uErr != nil {
			return store.UserRecord{}, uErr
		}
		if err := tx.Commit(ctx); err != nil {
			return store.UserRecord{}, mapPGErr(err)
		}
		return u, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return store.UserRecord{}, mapPGErr(err)
	}

	if newUser.State == "" {
		newUser.State = protocol.UserStateActive
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO users (
			id, handle, email, email_verified, password_hash,
			display_name, avatar_url, status_text, state, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		newUser.ID, newUser.Handle, newUser.Email, newUser.EmailVerified, newUser.PasswordHash,
		newUser.DisplayName, newUser.AvatarURL, newUser.StatusText, string(newUser.State),
		newUser.CreatedAt, newUser.UpdatedAt,
	); err != nil {
		return store.UserRecord{}, mapPGErr(err)
	}

	rawJSON, err := store.MarshalJSONString(identity.RawClaims, "{}")
	if err != nil {
		return store.UserRecord{}, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO user_sso_identities (
			provider, subject, user_id, issuer, raw_claims_json, linked_at
		) VALUES ($1, $2, $3, $4, $5, $6)`,
		identity.Provider, identity.Subject, newUser.ID, identity.Issuer, rawJSON, identity.LinkedAt,
	); err != nil {
		return store.UserRecord{}, mapPGErr(err)
	}

	if err := tx.Commit(ctx); err != nil {
		return store.UserRecord{}, mapPGErr(err)
	}
	return newUser, nil
}

func (s *PGStore) CreateAuthSession(ctx context.Context, sess store.AuthSessionRecord) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO auth_sessions (
			id, user_id, token_family_id, refresh_token_hash, device_id,
			device_name, client_kind, expires_at, revoked_at, rotated,
			replaced_by_session_id, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		sess.ID, sess.UserID, sess.TokenFamilyID, sess.RefreshTokenHash, sess.DeviceID,
		sess.DeviceName, string(sess.ClientKind), sess.ExpiresAt, sess.RevokedAt, sess.Rotated,
		sess.ReplacedBySessionID, sess.CreatedAt,
	)
	return mapPGErr(err)
}

func scanPGSession(row pgx.Row) (store.AuthSessionRecord, error) {
	var sess store.AuthSessionRecord
	var ck string
	var revoked sql.NullInt64
	var replaced sql.NullString
	err := row.Scan(
		&sess.ID, &sess.UserID, &sess.TokenFamilyID, &sess.RefreshTokenHash, &sess.DeviceID,
		&sess.DeviceName, &ck, &sess.ExpiresAt, &revoked, &sess.Rotated, &replaced, &sess.CreatedAt,
	)
	if err != nil {
		return store.AuthSessionRecord{}, mapPGErr(err)
	}
	sess.ClientKind = protocol.ClientKind(ck)
	if revoked.Valid {
		v := revoked.Int64
		sess.RevokedAt = &v
	}
	if replaced.Valid {
		v := replaced.String
		sess.ReplacedBySessionID = &v
	}
	return sess, nil
}

func (s *PGStore) GetAuthSessionByID(ctx context.Context, sessionID string) (store.AuthSessionRecord, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT id, user_id, token_family_id, refresh_token_hash, device_id,
		       device_name, client_kind, expires_at, revoked_at, rotated,
		       replaced_by_session_id, created_at
		FROM auth_sessions WHERE id = $1`, sessionID)
	return scanPGSession(row)
}

func (s *PGStore) RotateAuthSession(ctx context.Context, oldRefreshTokenHash string, newSess store.AuthSessionRecord, now int64) (store.AuthSessionRecord, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return store.AuthSessionRecord{}, mapPGErr(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	row := tx.QueryRow(ctx, `
		SELECT id, user_id, token_family_id, refresh_token_hash, device_id,
		       device_name, client_kind, expires_at, revoked_at, rotated,
		       replaced_by_session_id, created_at
		FROM auth_sessions WHERE refresh_token_hash = $1 FOR UPDATE`, oldRefreshTokenHash)
	oldSess, scanErr := scanPGSession(row)
	if scanErr != nil {
		if errors.Is(scanErr, store.ErrNotFound) {
			return store.AuthSessionRecord{}, store.ErrInvalidRefreshToken
		}
		return store.AuthSessionRecord{}, scanErr
	}

	if oldSess.Rotated || oldSess.RevokedAt != nil {
		if _, err := tx.Exec(ctx, `
			UPDATE auth_sessions
			SET revoked_at = COALESCE(revoked_at, $1)
			WHERE token_family_id = $2 AND revoked_at IS NULL`,
			now, oldSess.TokenFamilyID,
		); err != nil {
			return store.AuthSessionRecord{}, mapPGErr(err)
		}
		if err := tx.Commit(ctx); err != nil {
			return store.AuthSessionRecord{}, mapPGErr(err)
		}
		return store.AuthSessionRecord{}, store.ErrRefreshTokenReused
	}

	if oldSess.ExpiresAt < now {
		return store.AuthSessionRecord{}, store.ErrInvalidRefreshToken
	}

	if _, err := tx.Exec(ctx, `
		UPDATE auth_sessions
		SET rotated = TRUE, revoked_at = $1, replaced_by_session_id = $2
		WHERE id = $3`,
		now, newSess.ID, oldSess.ID,
	); err != nil {
		return store.AuthSessionRecord{}, mapPGErr(err)
	}

	newSess.TokenFamilyID = oldSess.TokenFamilyID
	newSess.UserID = oldSess.UserID
	if _, err := tx.Exec(ctx, `
		INSERT INTO auth_sessions (
			id, user_id, token_family_id, refresh_token_hash, device_id,
			device_name, client_kind, expires_at, revoked_at, rotated,
			replaced_by_session_id, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, FALSE, NULL, $10)`,
		newSess.ID, newSess.UserID, newSess.TokenFamilyID, newSess.RefreshTokenHash, newSess.DeviceID,
		newSess.DeviceName, string(newSess.ClientKind), newSess.ExpiresAt, newSess.RevokedAt, newSess.CreatedAt,
	); err != nil {
		return store.AuthSessionRecord{}, mapPGErr(err)
	}

	if err := tx.Commit(ctx); err != nil {
		return store.AuthSessionRecord{}, mapPGErr(err)
	}
	return oldSess, nil
}

func (s *PGStore) RevokeAuthSession(ctx context.Context, sessionID, refreshTokenHash string, now int64) error {
	if sessionID != "" {
		tag, err := s.pool.Exec(ctx, `
			UPDATE auth_sessions SET revoked_at = COALESCE(revoked_at, $1) WHERE id = $2`, now, sessionID)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() == 0 {
			return store.ErrNotFound
		}
		return nil
	}
	if refreshTokenHash != "" {
		tag, err := s.pool.Exec(ctx, `
			UPDATE auth_sessions SET revoked_at = COALESCE(revoked_at, $1) WHERE refresh_token_hash = $2`, now, refreshTokenHash)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() == 0 {
			return store.ErrNotFound
		}
		return nil
	}
	return store.ErrNotFound
}

func (s *PGStore) SaveOIDCState(ctx context.Context, rec store.OIDCStateRecord) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO oidc_states (
			state, provider, code_challenge, code_challenge_method,
			redirect_uri, created_at, expires_at, consumed_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		rec.State, rec.Provider, rec.CodeChallenge, rec.CodeChallengeMethod,
		rec.RedirectURI, rec.CreatedAt, rec.ExpiresAt, rec.ConsumedAt,
	)
	return mapPGErr(err)
}

func (s *PGStore) ConsumeOIDCState(ctx context.Context, state, provider string, now int64) (store.OIDCStateRecord, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return store.OIDCStateRecord{}, mapPGErr(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var rec store.OIDCStateRecord
	var consumed sql.NullInt64
	err = tx.QueryRow(ctx, `
		SELECT state, provider, code_challenge, code_challenge_method,
		       redirect_uri, created_at, expires_at, consumed_at
		FROM oidc_states WHERE state = $1 AND provider = $2 FOR UPDATE`,
		state, provider,
	).Scan(&rec.State, &rec.Provider, &rec.CodeChallenge, &rec.CodeChallengeMethod,
		&rec.RedirectURI, &rec.CreatedAt, &rec.ExpiresAt, &consumed)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return store.OIDCStateRecord{}, store.ErrInvalidState
		}
		return store.OIDCStateRecord{}, mapPGErr(err)
	}
	if consumed.Valid || rec.ExpiresAt < now {
		return store.OIDCStateRecord{}, store.ErrInvalidState
	}
	if _, err := tx.Exec(ctx, `UPDATE oidc_states SET consumed_at = $1 WHERE state = $2`, now, state); err != nil {
		return store.OIDCStateRecord{}, mapPGErr(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return store.OIDCStateRecord{}, mapPGErr(err)
	}
	rec.ConsumedAt = &now
	return rec, nil
}

// --- InstanceStateStore ---

func (s *PGStore) GetInstanceKV(ctx context.Context, key string) (string, error) {
	var val string
	err := s.pool.QueryRow(ctx, `SELECT value FROM instance_keys WHERE key = $1`, key).Scan(&val)
	if err != nil {
		return "", mapPGErr(err)
	}
	return val, nil
}

func (s *PGStore) SetInstanceKV(ctx context.Context, key, value string, now int64) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO instance_keys (key, value, updated_at) VALUES ($1, $2, $3)
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at`,
		key, value, now,
	)
	return mapPGErr(err)
}

// --- HubStore ---

func normalizePair(u1, u2 string) (string, string) {
	if u1 < u2 {
		return u1, u2
	}
	return u2, u1
}

func (s *PGStore) ListFriends(ctx context.Context, userID string) (store.FriendsListData, error) {
	res := store.FriendsListData{
		Friends:          []protocol.FriendItemDto{},
		IncomingRequests: []protocol.FriendRequestDto{},
		OutgoingRequests: []protocol.FriendRequestDto{},
		Blocked:          []protocol.UserSummaryDto{},
	}

	rows, err := s.pool.Query(ctx, `
		SELECT f.id, f.user_a_id, f.user_b_id, f.requester_id, f.blocked_by_user_id,
		       f.state, f.created_at, f.updated_at,
		       u.id, u.handle, u.display_name, u.avatar_url, u.status_text,
		       dc.id
		FROM friendships f
		JOIN users u ON u.id = CASE WHEN f.user_a_id = $1 THEN f.user_b_id ELSE f.user_a_id END
		LEFT JOIN dm_conversations dc ON dc.pair_key = f.user_a_id || ':' || f.user_b_id
		WHERE f.user_a_id = $1 OR f.user_b_id = $1
		ORDER BY f.updated_at DESC`, userID)
	if err != nil {
		return res, mapPGErr(err)
	}
	defer rows.Close()

	for rows.Next() {
		var fid, ua, ub, reqID, st string
		var blockedBy, statusText, dmID sql.NullString
		var createdAt, updatedAt int64
		var peerID, peerHandle, peerDisplay, peerAvatar string
		if err := rows.Scan(
			&fid, &ua, &ub, &reqID, &blockedBy, &st, &createdAt, &updatedAt,
			&peerID, &peerHandle, &peerDisplay, &peerAvatar, &statusText, &dmID,
		); err != nil {
			return res, err
		}
		var stPtr *string
		if statusText.Valid && statusText.String != "" {
			v := statusText.String
			stPtr = &v
		}
		peerSummary := protocol.UserSummaryDto{
			ID:          peerID,
			Handle:      peerHandle,
			DisplayName: peerDisplay,
			AvatarURL:   peerAvatar,
			StatusText:  stPtr,
		}
		targetID := ub
		if reqID == ub {
			targetID = ua
		}

		switch protocol.FriendRequestState(st) {
		case protocol.FriendRequestStateAccepted:
			var dmPtr *string
			if dmID.Valid {
				v := dmID.String
				dmPtr = &v
			}
			res.Friends = append(res.Friends, protocol.FriendItemDto{
				User:             peerSummary,
				DMConversationID: dmPtr,
				SinceAt:          updatedAt,
			})
		case protocol.FriendRequestStatePending:
			dto := protocol.FriendRequestDto{
				ID:           fid,
				RequesterID:  reqID,
				TargetUserID: targetID,
				State:        protocol.FriendRequestStatePending,
				User:         peerSummary,
				CreatedAt:    createdAt,
				UpdatedAt:    updatedAt,
			}
			if reqID == userID {
				res.OutgoingRequests = append(res.OutgoingRequests, dto)
			} else {
				res.IncomingRequests = append(res.IncomingRequests, dto)
			}
		case protocol.FriendRequestStateBlocked:
			if !blockedBy.Valid || blockedBy.String == userID {
				res.Blocked = append(res.Blocked, peerSummary)
			}
		}
	}
	return res, rows.Err()
}

func (s *PGStore) CreateOrDedupFriendRequest(ctx context.Context, requesterID, targetUserID, newReqID string, now int64) (protocol.FriendRequestDto, bool, error) {
	if requesterID == targetUserID {
		return protocol.FriendRequestDto{}, false, store.ErrCannotFriendSelf
	}
	userA, userB := normalizePair(requesterID, targetUserID)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return protocol.FriendRequestDto{}, false, mapPGErr(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	targetUser, err := scanPGUser(tx.QueryRow(ctx, `
		SELECT id, handle, email, email_verified, password_hash,
		       display_name, avatar_url, status_text, state, created_at, updated_at
		FROM users WHERE id = $1`, targetUserID))
	if err != nil {
		return protocol.FriendRequestDto{}, false, err
	}

	var existingID, existingReqID, existingState string
	var createdAt, updatedAt int64
	err = tx.QueryRow(ctx, `
		SELECT id, requester_id, state, created_at, updated_at
		FROM friendships WHERE user_a_id = $1 AND user_b_id = $2 FOR UPDATE`,
		userA, userB,
	).Scan(&existingID, &existingReqID, &existingState, &createdAt, &updatedAt)
	if err == nil {
		switch protocol.FriendRequestState(existingState) {
		case protocol.FriendRequestStateBlocked:
			return protocol.FriendRequestDto{}, false, store.ErrUserBlocked
		case protocol.FriendRequestStateAccepted:
			return protocol.FriendRequestDto{}, false, store.ErrDuplicate
		case protocol.FriendRequestStatePending:
			targetID := userB
			if existingReqID == userB {
				targetID = userA
			}
			if err := tx.Commit(ctx); err != nil {
				return protocol.FriendRequestDto{}, false, mapPGErr(err)
			}
			return protocol.FriendRequestDto{
				ID:           existingID,
				RequesterID:  existingReqID,
				TargetUserID: targetID,
				State:        protocol.FriendRequestStatePending,
				User:         targetUser.ToSummary(),
				CreatedAt:    createdAt,
				UpdatedAt:    updatedAt,
			}, true, nil
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return protocol.FriendRequestDto{}, false, mapPGErr(err)
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO friendships (
			id, user_a_id, user_b_id, requester_id, blocked_by_user_id,
			state, created_at, updated_at
		) VALUES ($1, $2, $3, $4, NULL, 'pending', $5, $5)`,
		newReqID, userA, userB, requesterID, now,
	); err != nil {
		return protocol.FriendRequestDto{}, false, mapPGErr(err)
	}

	if err := tx.Commit(ctx); err != nil {
		return protocol.FriendRequestDto{}, false, mapPGErr(err)
	}
	return protocol.FriendRequestDto{
		ID:           newReqID,
		RequesterID:  requesterID,
		TargetUserID: targetUserID,
		State:        protocol.FriendRequestStatePending,
		User:         targetUser.ToSummary(),
		CreatedAt:    now,
		UpdatedAt:    now,
	}, false, nil
}

func (s *PGStore) UpdateFriendRequest(ctx context.Context, reqID, actorUserID string, action protocol.FriendRequestAction, now int64) (protocol.FriendRequestDto, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return protocol.FriendRequestDto{}, mapPGErr(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var userA, userB, requesterID, curState string
	var createdAt, updatedAt int64
	err = tx.QueryRow(ctx, `
		SELECT user_a_id, user_b_id, requester_id, state, created_at, updated_at
		FROM friendships WHERE id = $1 FOR UPDATE`, reqID,
	).Scan(&userA, &userB, &requesterID, &curState, &createdAt, &updatedAt)
	if err != nil {
		return protocol.FriendRequestDto{}, mapPGErr(err)
	}
	if actorUserID != userA && actorUserID != userB {
		return protocol.FriendRequestDto{}, store.ErrNotFound
	}
	targetUserID := userB
	if requesterID == userB {
		targetUserID = userA
	}
	peerID := userB
	if actorUserID == userB {
		peerID = userA
	}
	peerUser, err := scanPGUser(tx.QueryRow(ctx, `
		SELECT id, handle, email, email_verified, password_hash,
		       display_name, avatar_url, status_text, state, created_at, updated_at
		FROM users WHERE id = $1`, peerID))
	if err != nil {
		return protocol.FriendRequestDto{}, err
	}

	var outState protocol.FriendRequestState
	switch action {
	case protocol.FriendRequestActionAccept:
		if actorUserID != targetUserID {
			return protocol.FriendRequestDto{}, store.ErrConflict
		}
		if curState == string(protocol.FriendRequestStateBlocked) {
			return protocol.FriendRequestDto{}, store.ErrUserBlocked
		}
		if _, err := tx.Exec(ctx, `UPDATE friendships SET state = 'accepted', updated_at = $1 WHERE id = $2`, now, reqID); err != nil {
			return protocol.FriendRequestDto{}, mapPGErr(err)
		}
		outState = protocol.FriendRequestStateAccepted
	case protocol.FriendRequestActionReject:
		if actorUserID != targetUserID {
			return protocol.FriendRequestDto{}, store.ErrConflict
		}
		if _, err := tx.Exec(ctx, `DELETE FROM friendships WHERE id = $1`, reqID); err != nil {
			return protocol.FriendRequestDto{}, mapPGErr(err)
		}
		outState = protocol.FriendRequestStatePending
	case protocol.FriendRequestActionBlock:
		if _, err := tx.Exec(ctx, `
			UPDATE friendships SET state = 'blocked', blocked_by_user_id = $1, updated_at = $2 WHERE id = $3`,
			actorUserID, now, reqID,
		); err != nil {
			return protocol.FriendRequestDto{}, mapPGErr(err)
		}
		outState = protocol.FriendRequestStateBlocked
	default:
		return protocol.FriendRequestDto{}, fmt.Errorf("%w: invalid action %s", store.ErrConflict, action)
	}

	if err := tx.Commit(ctx); err != nil {
		return protocol.FriendRequestDto{}, mapPGErr(err)
	}
	return protocol.FriendRequestDto{
		ID:           reqID,
		RequesterID:  requesterID,
		TargetUserID: targetUserID,
		State:        outState,
		User:         peerUser.ToSummary(),
		CreatedAt:    createdAt,
		UpdatedAt:    now,
	}, nil
}

func (s *PGStore) CreateDmConversationIdempotent(ctx context.Context, kind protocol.DmKind, memberIDs []string, newDmID string, now int64) (protocol.DmConversationDto, bool, error) {
	members := store.NormalizeStringsSet(memberIDs)
	if kind == "" {
		kind = protocol.DmKindDirect
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return protocol.DmConversationDto{}, false, mapPGErr(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var pairKey *string
	if kind == protocol.DmKindDirect {
		if len(members) != 2 {
			return protocol.DmConversationDto{}, false, fmt.Errorf("%w: direct DM requires 2 unique members", store.ErrConflict)
		}
		uA, uB := normalizePair(members[0], members[1])
		var fState string
		err := tx.QueryRow(ctx, `SELECT state FROM friendships WHERE user_a_id = $1 AND user_b_id = $2`, uA, uB).Scan(&fState)
		if err == nil && fState == string(protocol.FriendRequestStateBlocked) {
			return protocol.DmConversationDto{}, false, store.ErrUserBlocked
		} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return protocol.DmConversationDto{}, false, mapPGErr(err)
		}

		pk := uA + ":" + uB
		pairKey = &pk
		var existingID string
		err = tx.QueryRow(ctx, `SELECT id FROM dm_conversations WHERE pair_key = $1`, pk).Scan(&existingID)
		if err == nil {
			dto, gErr := s.getDmConversationQ(ctx, tx, existingID)
			if gErr != nil {
				return protocol.DmConversationDto{}, false, gErr
			}
			if err := tx.Commit(ctx); err != nil {
				return protocol.DmConversationDto{}, false, mapPGErr(err)
			}
			return dto, true, nil
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return protocol.DmConversationDto{}, false, mapPGErr(err)
		}
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO dm_conversations (id, kind, pair_key, last_seq, updated_at, created_at)
		VALUES ($1, $2, $3, 0, $4, $4)`,
		newDmID, string(kind), pairKey, now,
	); err != nil {
		return protocol.DmConversationDto{}, false, mapPGErr(err)
	}
	for _, uid := range members {
		if _, err := tx.Exec(ctx, `
			INSERT INTO dm_members (dm_id, user_id, read_seq, pinned, muted, joined_at)
			VALUES ($1, $2, 0, FALSE, FALSE, $3)`,
			newDmID, uid, now,
		); err != nil {
			return protocol.DmConversationDto{}, false, mapPGErr(err)
		}
	}

	dto, err := s.getDmConversationQ(ctx, tx, newDmID)
	if err != nil {
		return protocol.DmConversationDto{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return protocol.DmConversationDto{}, false, mapPGErr(err)
	}
	return dto, false, nil
}

func (s *PGStore) getDmConversationQ(ctx context.Context, q pgQuerier, dmID string) (protocol.DmConversationDto, error) {
	var dto protocol.DmConversationDto
	var kind string
	var pk sql.NullString
	err := q.QueryRow(ctx, `
		SELECT id, kind, pair_key, last_seq, updated_at, created_at
		FROM dm_conversations WHERE id = $1`, dmID,
	).Scan(&dto.ID, &kind, &pk, &dto.LastSeq, &dto.UpdatedAt, &dto.CreatedAt)
	if err != nil {
		return protocol.DmConversationDto{}, mapPGErr(err)
	}
	dto.Kind = protocol.DmKind(kind)
	if pk.Valid {
		v := pk.String
		dto.PairKey = &v
	}

	mRows, err := q.Query(ctx, `
		SELECT m.user_id, m.joined_at, m.read_seq,
		       u.handle, u.display_name, u.avatar_url, u.status_text
		FROM dm_members m
		JOIN users u ON u.id = m.user_id
		WHERE m.dm_id = $1 ORDER BY m.joined_at ASC`, dmID)
	if err != nil {
		return protocol.DmConversationDto{}, mapPGErr(err)
	}
	defer mRows.Close()

	dto.Members = []protocol.DmMemberDto{}
	for mRows.Next() {
		var mem protocol.DmMemberDto
		var h, dn, av, st string
		if err := mRows.Scan(&mem.UserID, &mem.JoinedAt, &mem.ReadSeq, &h, &dn, &av, &st); err != nil {
			return protocol.DmConversationDto{}, err
		}
		var stPtr *string
		if st != "" {
			stPtr = &st
		}
		mem.User = &protocol.UserSummaryDto{
			ID:          mem.UserID,
			Handle:      h,
			DisplayName: dn,
			AvatarURL:   av,
			StatusText:  stPtr,
		}
		dto.Members = append(dto.Members, mem)
	}
	if err := mRows.Err(); err != nil {
		return protocol.DmConversationDto{}, err
	}

	if dto.LastSeq > 0 {
		msgRow := q.QueryRow(ctx, `
			SELECT id, dm_id, seq, sender_id, client_msg_id, kind, body_json,
			       created_at, edited_at, recalled_at
			FROM dm_messages WHERE dm_id = $1 AND seq = $2`, dmID, dto.LastSeq)
		lm, lErr := scanPGDmMessage(msgRow)
		if lErr == nil {
			dto.LastMessage = &lm
		}
	}

	return dto, nil
}

func (s *PGStore) GetDmConversation(ctx context.Context, dmID string) (protocol.DmConversationDto, error) {
	return s.getDmConversationQ(ctx, s.pool, dmID)
}

func (s *PGStore) ListDmConversations(ctx context.Context, userID string) ([]protocol.DmConversationDto, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT dc.id FROM dm_conversations dc
		JOIN dm_members dm ON dm.dm_id = dc.id
		WHERE dm.user_id = $1
		ORDER BY dc.updated_at DESC`, userID)
	if err != nil {
		return nil, mapPGErr(err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	out := make([]protocol.DmConversationDto, 0, len(ids))
	for _, id := range ids {
		dto, err := s.getDmConversationQ(ctx, s.pool, id)
		if err != nil {
			return nil, err
		}
		out = append(out, dto)
	}
	return out, nil
}

func (s *PGStore) IsDmMember(ctx context.Context, dmID, userID string) (bool, error) {
	var count int
	err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM dm_members WHERE dm_id = $1 AND user_id = $2`, dmID, userID).Scan(&count)
	if err != nil {
		return false, mapPGErr(err)
	}
	return count > 0, nil
}

func scanPGDmMessage(row pgx.Row) (protocol.DmMessageDto, error) {
	var m protocol.DmMessageDto
	var kind, bodyStr string
	var edited, recalled sql.NullInt64
	err := row.Scan(
		&m.ID, &m.DMID, &m.Seq, &m.SenderID, &m.ClientMsgID,
		&kind, &bodyStr, &m.CreatedAt, &edited, &recalled,
	)
	if err != nil {
		return protocol.DmMessageDto{}, mapPGErr(err)
	}
	m.Kind = protocol.DmMessageKind(kind)
	if edited.Valid {
		v := edited.Int64
		m.EditedAt = &v
	}
	if recalled.Valid {
		v := recalled.Int64
		m.RecalledAt = &v
	}
	if err := store.UnmarshalJSONString(bodyStr, &m.BodyJSON); err != nil {
		return protocol.DmMessageDto{}, err
	}
	if m.BodyJSON == nil {
		m.BodyJSON = map[string]json.RawMessage{}
	}
	return m, nil
}

func (s *PGStore) InsertDmMessageIdempotent(ctx context.Context, msg store.DMMessageRecord) (protocol.DmMessageDto, bool, error) {
	if msg.Kind == "" {
		msg.Kind = protocol.DmMessageKindText
	}
	bodyStr, err := store.MarshalJSONString(msg.BodyJSON, "{}")
	if err != nil {
		return protocol.DmMessageDto{}, false, err
	}
	if len(bodyStr) > store.DMMessageBodyMaxBytes {
		return protocol.DmMessageDto{}, false, fmt.Errorf("%w: dm body_json is %d bytes (max %d)", store.ErrPayloadTooLarge, len(bodyStr), store.DMMessageBodyMaxBytes)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return protocol.DmMessageDto{}, false, mapPGErr(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var convKind string
	var pairKey sql.NullString
	var lastSeq int64
	err = tx.QueryRow(ctx, `
		SELECT kind, pair_key, last_seq FROM dm_conversations WHERE id = $1 FOR UPDATE`, msg.DMID,
	).Scan(&convKind, &pairKey, &lastSeq)
	if err != nil {
		return protocol.DmMessageDto{}, false, mapPGErr(err)
	}

	if convKind == string(protocol.DmKindDirect) && pairKey.Valid {
		parts := strings.SplitN(pairKey.String, ":", 2)
		if len(parts) == 2 {
			var fState string
			fErr := tx.QueryRow(ctx, `SELECT state FROM friendships WHERE user_a_id = $1 AND user_b_id = $2`, parts[0], parts[1]).Scan(&fState)
			if fErr == nil && fState == string(protocol.FriendRequestStateBlocked) {
				return protocol.DmMessageDto{}, false, store.ErrUserBlocked
			}
		}
	}

	existing, gErr := scanPGDmMessage(tx.QueryRow(ctx, `
		SELECT id, dm_id, seq, sender_id, client_msg_id, kind, body_json,
		       created_at, edited_at, recalled_at
		FROM dm_messages WHERE dm_id = $1 AND sender_id = $2 AND client_msg_id = $3`,
		msg.DMID, msg.SenderID, msg.ClientMsgID,
	))
	if gErr == nil {
		if err := tx.Commit(ctx); err != nil {
			return protocol.DmMessageDto{}, false, mapPGErr(err)
		}
		return existing, true, nil
	}
	if !errors.Is(gErr, store.ErrNotFound) {
		return protocol.DmMessageDto{}, false, gErr
	}

	nextSeq := lastSeq + 1
	if _, err := tx.Exec(ctx, `
		UPDATE dm_conversations SET last_seq = $1, updated_at = $2 WHERE id = $3`,
		nextSeq, msg.CreatedAt, msg.DMID,
	); err != nil {
		return protocol.DmMessageDto{}, false, mapPGErr(err)
	}

	msg.Seq = nextSeq
	if _, err := tx.Exec(ctx, `
		INSERT INTO dm_messages (
			dm_id, seq, id, sender_id, client_msg_id, kind, body_json,
			created_at, edited_at, recalled_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		msg.DMID, msg.Seq, msg.ID, msg.SenderID, msg.ClientMsgID,
		string(msg.Kind), bodyStr, msg.CreatedAt, msg.EditedAt, msg.RecalledAt,
	); err != nil {
		return protocol.DmMessageDto{}, false, mapPGErr(err)
	}

	// Sending only reads our own message if there was no unread gap.
	if _, err := tx.Exec(ctx, `
		UPDATE dm_members SET read_seq = $1
		WHERE dm_id = $2 AND user_id = $3 AND read_seq = $4`,
		nextSeq, msg.DMID, msg.SenderID, lastSeq,
	); err != nil {
		return protocol.DmMessageDto{}, false, mapPGErr(err)
	}

	if err := tx.Commit(ctx); err != nil {
		return protocol.DmMessageDto{}, false, mapPGErr(err)
	}

	return protocol.DmMessageDto{
		ID:          msg.ID,
		DMID:        msg.DMID,
		Seq:         msg.Seq,
		SenderID:    msg.SenderID,
		ClientMsgID: msg.ClientMsgID,
		Kind:        msg.Kind,
		BodyJSON:    store.NormalizeRawMap(msg.BodyJSON),
		CreatedAt:   msg.CreatedAt,
		EditedAt:    msg.EditedAt,
		RecalledAt:  msg.RecalledAt,
	}, false, nil
}

func (s *PGStore) ListDmMessages(ctx context.Context, dmID string, afterSeq, beforeSeq *int64, limit int) (protocol.DmMessagesPageResponse, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}

	var rows pgx.Rows
	var err error
	desc := false
	if afterSeq != nil {
		rows, err = s.pool.Query(ctx, `
			SELECT id, dm_id, seq, sender_id, client_msg_id, kind, body_json,
			       created_at, edited_at, recalled_at
			FROM dm_messages WHERE dm_id = $1 AND seq > $2 ORDER BY seq ASC LIMIT $3`,
			dmID, *afterSeq, limit+1)
	} else if beforeSeq != nil {
		desc = true
		rows, err = s.pool.Query(ctx, `
			SELECT id, dm_id, seq, sender_id, client_msg_id, kind, body_json,
			       created_at, edited_at, recalled_at
			FROM dm_messages WHERE dm_id = $1 AND seq < $2 ORDER BY seq DESC LIMIT $3`,
			dmID, *beforeSeq, limit+1)
	} else {
		desc = true
		rows, err = s.pool.Query(ctx, `
			SELECT id, dm_id, seq, sender_id, client_msg_id, kind, body_json,
			       created_at, edited_at, recalled_at
			FROM dm_messages WHERE dm_id = $1 ORDER BY seq DESC LIMIT $2`,
			dmID, limit+1)
	}
	if err != nil {
		return protocol.DmMessagesPageResponse{}, mapPGErr(err)
	}
	defer rows.Close()

	items := []protocol.DmMessageDto{}
	for rows.Next() {
		m, err := scanPGDmMessage(rows)
		if err != nil {
			return protocol.DmMessagesPageResponse{}, err
		}
		items = append(items, m)
	}
	if err := rows.Err(); err != nil {
		return protocol.DmMessagesPageResponse{}, err
	}

	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}
	if desc && len(items) > 1 {
		for i, j := 0, len(items)-1; i < j; i, j = i+1, j-1 {
			items[i], items[j] = items[j], items[i]
		}
	}

	resp := protocol.DmMessagesPageResponse{
		Items:   items,
		HasMore: hasMore,
	}
	if len(items) > 0 {
		first := items[0].Seq
		last := items[len(items)-1].Seq
		resp.NextAfterSeq = &last
		resp.NextBeforeSeq = &first
	}
	return resp, nil
}

func (s *PGStore) UpdateDmReadAck(ctx context.Context, dmID, userID string, readSeq int64) (int64, error) {
	var saved int64
	err := s.pool.QueryRow(ctx, `
		UPDATE dm_members SET read_seq = GREATEST(read_seq, LEAST($1, (SELECT last_seq FROM dm_conversations WHERE id = $2)))
		WHERE dm_id = $2 AND user_id = $3 RETURNING read_seq`, readSeq, dmID, userID).Scan(&saved)
	return saved, mapPGErr(err)
}

func scanPGRegisteredChannel(row pgx.Row) (store.RegisteredChannelRecord, error) {
	var r store.RegisteredChannelRecord
	var hm, pt string
	var lastHb, licExp sql.NullInt64
	err := row.Scan(
		&r.ID, &r.OwnerUserID, &hm, &r.Name, &r.Description, &r.AvatarURL, &r.EndpointURL,
		&r.IsPublicListed, &r.InstancePubkeyHex, &r.ChannelSecretHash, &pt,
		&r.MaxMembers, &r.MaxWorkerDevices, &r.RelayEnabled, &r.AllowLocalAuth, &r.GraceDays,
		&lastHb, &r.ReportedMembers, &r.ReportedWorkers, &licExp, &r.CreatedAt, &r.UpdatedAt,
	)
	if err != nil {
		return store.RegisteredChannelRecord{}, mapPGErr(err)
	}
	r.HostMode = protocol.HostMode(hm)
	r.PlanTier = protocol.PlanTier(pt)
	if lastHb.Valid {
		v := lastHb.Int64
		r.LastHeartbeatAt = &v
	}
	if licExp.Valid {
		v := licExp.Int64
		r.LicenseExpiresAt = &v
	}
	return r, nil
}

func (s *PGStore) RegisterChannel(ctx context.Context, rec store.RegisteredChannelRecord) (store.RegisteredChannelRecord, error) {
	if rec.PlanTier == "" {
		rec.PlanTier = protocol.PlanTierFree
	}
	if rec.MaxMembers == 0 {
		rec.MaxMembers = 10
	}
	if rec.MaxWorkerDevices == 0 {
		rec.MaxWorkerDevices = 3
	}
	if rec.GraceDays == 0 {
		rec.GraceDays = 7
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO registered_channels (
			id, owner_user_id, host_mode, name, description, avatar_url, endpoint_url,
			is_public_listed, instance_pubkey_hex, channel_secret_hash, plan_tier,
			max_members, max_worker_devices, relay_enabled, allow_local_auth, grace_days,
			last_heartbeat_at, reported_members, reported_workers, license_expires_at,
			created_at, updated_at
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7,
			$8, $9, $10, $11,
			$12, $13, $14, $15, $16,
			$17, $18, $19, $20,
			$21, $22
		)`,
		rec.ID, rec.OwnerUserID, string(rec.HostMode), rec.Name, rec.Description, rec.AvatarURL, rec.EndpointURL,
		rec.IsPublicListed, rec.InstancePubkeyHex, rec.ChannelSecretHash, string(rec.PlanTier),
		rec.MaxMembers, rec.MaxWorkerDevices, rec.RelayEnabled, rec.AllowLocalAuth, rec.GraceDays,
		rec.LastHeartbeatAt, rec.ReportedMembers, rec.ReportedWorkers, rec.LicenseExpiresAt,
		rec.CreatedAt, rec.UpdatedAt,
	)
	if err != nil {
		return store.RegisteredChannelRecord{}, mapPGErr(err)
	}
	return rec, nil
}

func (s *PGStore) GetRegisteredChannel(ctx context.Context, channelID string) (store.RegisteredChannelRecord, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT id, owner_user_id, host_mode, name, description, avatar_url, endpoint_url,
		       is_public_listed, instance_pubkey_hex, channel_secret_hash, plan_tier,
		       max_members, max_worker_devices, relay_enabled, allow_local_auth, grace_days,
		       last_heartbeat_at, reported_members, reported_workers, license_expires_at,
		       created_at, updated_at
		FROM registered_channels WHERE id = $1`, channelID)
	return scanPGRegisteredChannel(row)
}

func (s *PGStore) UpdateChannelHeartbeat(ctx context.Context, channelID, instancePubkeyHex string, reportedMembers, reportedWorkers int32, now int64) (store.RegisteredChannelRecord, error) {
	row := s.pool.QueryRow(ctx, `
		UPDATE registered_channels
		SET instance_pubkey_hex = CASE WHEN instance_pubkey_hex = '' THEN lower($2) ELSE instance_pubkey_hex END,
		    reported_members = $3,
		    reported_workers = $4,
		    last_heartbeat_at = $5,
		    updated_at = $5
		WHERE id = $1 AND (instance_pubkey_hex = '' OR lower(instance_pubkey_hex) = lower($2))
		RETURNING id, owner_user_id, host_mode, name, description, avatar_url, endpoint_url,
		          is_public_listed, instance_pubkey_hex, channel_secret_hash, plan_tier,
		          max_members, max_worker_devices, relay_enabled, allow_local_auth, grace_days,
		          last_heartbeat_at, reported_members, reported_workers, license_expires_at,
		          created_at, updated_at`,
		channelID, instancePubkeyHex, reportedMembers, reportedWorkers, now,
	)
	return scanPGRegisteredChannel(row)
}

func (s *PGStore) EntitleRegisteredChannel(ctx context.Context, channelID string, planTier protocol.PlanTier, maxMembers, maxWorkers int32, relayEnabled, allowLocalAuth bool, graceDays int32, licenseExpiresAt *int64, now int64) (store.RegisteredChannelRecord, error) {
	row := s.pool.QueryRow(ctx, `
		UPDATE registered_channels
		SET plan_tier = $2,
		    max_members = $3,
		    max_worker_devices = $4,
		    relay_enabled = $5,
		    allow_local_auth = $6,
		    grace_days = $7,
		    license_expires_at = $8,
		    updated_at = $9
		WHERE id = $1
		RETURNING id, owner_user_id, host_mode, name, description, avatar_url, endpoint_url,
		          is_public_listed, instance_pubkey_hex, channel_secret_hash, plan_tier,
		          max_members, max_worker_devices, relay_enabled, allow_local_auth, grace_days,
		          last_heartbeat_at, reported_members, reported_workers, license_expires_at,
		          created_at, updated_at`,
		channelID, string(planTier), maxMembers, maxWorkers, relayEnabled, allowLocalAuth, graceDays, licenseExpiresAt, now,
	)
	return scanPGRegisteredChannel(row)
}

func (s *PGStore) SearchPublicDirectory(ctx context.Context, q string, kind protocol.DirectoryKind, cursor string, limit int) (store.PublicDirectoryResult, error) {
	if kind == "" {
		kind = protocol.DirectoryKindAll
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	res := store.PublicDirectoryResult{
		Channels: []protocol.PublicChannelDto{},
		Agents:   []protocol.PublicAgentCardDto{},
	}

	likePat := "%" + store.EscapeLikePattern(strings.TrimSpace(q)) + "%"

	if kind == protocol.DirectoryKindAll || kind == protocol.DirectoryKindChannel {
		rows, err := s.pool.Query(ctx, `
			SELECT rc.id, rc.name, rc.description, rc.host_mode, rc.endpoint_url,
			       GREATEST(rc.reported_members, (SELECT COUNT(*) FROM channel_members cm WHERE cm.channel_id = rc.id)),
			       (SELECT COUNT(*) FROM agent_profiles ap WHERE ap.channel_id = rc.id AND ap.state = 'active')
			FROM registered_channels rc
			WHERE rc.is_public_listed = TRUE
			  AND ($1 = '%%' OR rc.name ILIKE $1 ESCAPE '\' OR rc.description ILIKE $1 ESCAPE '\')
			ORDER BY rc.created_at DESC
			LIMIT $2`, likePat, limit)
		if err != nil {
			return res, mapPGErr(err)
		}
		defer rows.Close()
		for rows.Next() {
			var c protocol.PublicChannelDto
			var hm, ep string
			if err := rows.Scan(&c.ID, &c.Name, &c.Description, &hm, &ep, &c.MemberCount, &c.AgentCount); err != nil {
				return res, err
			}
			c.HostMode = protocol.HostMode(hm)
			if ep != "" {
				c.EndpointURL = &ep
			}
			res.Channels = append(res.Channels, c)
		}
		if err := rows.Err(); err != nil {
			return res, err
		}
	}

	if kind == protocol.DirectoryKindAll || kind == protocol.DirectoryKindAgent {
		rows, err := s.pool.Query(ctx, `
			SELECT ap.id, ap.channel_id, rc.name, ap.handle, ap.display_name, ap.avatar_pet_key, ap.bio_card_json
			FROM agent_profiles ap
			JOIN registered_channels rc ON rc.id = ap.channel_id
			WHERE rc.is_public_listed = TRUE AND ap.state = 'active'
			  AND ($1 = '%%' OR ap.handle ILIKE $1 ESCAPE '\' OR ap.display_name ILIKE $1 ESCAPE '\')
			ORDER BY ap.created_at DESC
			LIMIT $2`, likePat, limit)
		if err != nil {
			return res, mapPGErr(err)
		}
		defer rows.Close()
		for rows.Next() {
			var a protocol.PublicAgentCardDto
			var bioStr string
			if err := rows.Scan(&a.ID, &a.ChannelID, &a.ChannelName, &a.Handle, &a.DisplayName, &a.AvatarPetKey, &bioStr); err != nil {
				return res, err
			}
			if err := store.UnmarshalJSONString(bioStr, &a.BioCard); err != nil {
				return res, err
			}
			a.BioCard = store.NormalizeRawMap(a.BioCard)
			res.Agents = append(res.Agents, a)
		}
		if err := rows.Err(); err != nil {
			return res, err
		}
	}

	return res, nil
}
