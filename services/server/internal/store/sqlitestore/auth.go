package sqlitestore

import (
	"context"
	"database/sql"
	"errors"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// --- AuthStore (Enterprise allow_local_auth=true mode on local_* tables) ---

func (s *SQLiteStore) CreateUser(ctx context.Context, user store.UserRecord) (store.UserRecord, error) {
	if user.State == "" {
		user.State = protocol.UserStateActive
	}
	var emailVerified int
	if user.EmailVerified {
		emailVerified = 1
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO local_users (
			id, handle, email, email_verified, password_hash,
			display_name, avatar_url, status_text, state, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		user.ID, user.Handle, user.Email, emailVerified, user.PasswordHash,
		user.DisplayName, user.AvatarURL, user.StatusText, string(user.State),
		user.CreatedAt, user.UpdatedAt,
	)
	if err != nil {
		return store.UserRecord{}, mapSQLiteErr(err)
	}
	return user, nil
}

func scanLocalUser(row interface{ Scan(...any) error }) (store.UserRecord, error) {
	var u store.UserRecord
	var emailVerified int
	var state string
	err := row.Scan(
		&u.ID, &u.Handle, &u.Email, &emailVerified, &u.PasswordHash,
		&u.DisplayName, &u.AvatarURL, &u.StatusText, &state, &u.CreatedAt, &u.UpdatedAt,
	)
	if err != nil {
		return store.UserRecord{}, mapSQLiteErr(err)
	}
	u.EmailVerified = emailVerified != 0
	u.State = protocol.UserState(state)
	return u, nil
}

func (s *SQLiteStore) GetUserByID(ctx context.Context, userID string) (store.UserRecord, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, handle, email, email_verified, password_hash,
		       display_name, avatar_url, status_text, state, created_at, updated_at
		FROM local_users WHERE id = ?`, userID)
	return scanLocalUser(row)
}

func (s *SQLiteStore) GetUserByIdentifier(ctx context.Context, identifier string) (store.UserRecord, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, handle, email, email_verified, password_hash,
		       display_name, avatar_url, status_text, state, created_at, updated_at
		FROM local_users
		WHERE LOWER(handle) = LOWER(?) OR LOWER(email) = LOWER(?)
		LIMIT 1`, identifier, identifier)
	return scanLocalUser(row)
}

func (s *SQLiteStore) UpdateUserProfile(ctx context.Context, userID string, patch store.UserProfilePatch, now int64) (store.UserRecord, error) {
	var updated store.UserRecord
	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		cur, err := scanLocalUser(tx.QueryRowContext(ctx, `
			SELECT id, handle, email, email_verified, password_hash,
			       display_name, avatar_url, status_text, state, created_at, updated_at
			FROM local_users WHERE id = ?`, userID))
		if err != nil {
			return err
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

		if _, err := tx.ExecContext(ctx, `
			UPDATE local_users
			SET display_name = ?, avatar_url = ?, status_text = ?, updated_at = ?
			WHERE id = ?`,
			cur.DisplayName, cur.AvatarURL, cur.StatusText, cur.UpdatedAt, userID,
		); err != nil {
			return mapSQLiteErr(err)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE channel_members
			SET display_name = ?, avatar_url = ?, updated_at = ?
			WHERE user_id = ?`,
			cur.DisplayName, cur.AvatarURL, cur.UpdatedAt, userID,
		); err != nil {
			return mapSQLiteErr(err)
		}
		updated = cur
		return nil
	})
	if err != nil {
		return store.UserRecord{}, err
	}
	return updated, nil
}

func (s *SQLiteStore) UpsertSSOIdentity(ctx context.Context, identity store.SSOIdentityRecord, newUser store.UserRecord) (store.UserRecord, error) {
	var result store.UserRecord
	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		var existingUserID string
		err := tx.QueryRowContext(ctx, `
			SELECT user_id FROM local_user_sso_identities WHERE provider = ? AND subject = ? AND issuer = ?`,
			identity.Provider, identity.Subject, identity.Issuer,
		).Scan(&existingUserID)
		if err == nil {
			row := tx.QueryRowContext(ctx, `
				SELECT id, handle, email, email_verified, password_hash,
				       display_name, avatar_url, status_text, state, created_at, updated_at
				FROM local_users WHERE id = ?`, existingUserID)
			u, uErr := scanLocalUser(row)
			if uErr != nil {
				return uErr
			}
			result = u
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return mapSQLiteErr(err)
		}

		if newUser.State == "" {
			newUser.State = protocol.UserStateActive
		}
		var ev int
		if newUser.EmailVerified {
			ev = 1
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO local_users (
				id, handle, email, email_verified, password_hash,
				display_name, avatar_url, status_text, state, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			newUser.ID, newUser.Handle, newUser.Email, ev, newUser.PasswordHash,
			newUser.DisplayName, newUser.AvatarURL, newUser.StatusText, string(newUser.State),
			newUser.CreatedAt, newUser.UpdatedAt,
		); err != nil {
			return mapSQLiteErr(err)
		}

		rawJSON, err := store.MarshalJSONString(identity.RawClaims, "{}")
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO local_user_sso_identities (
				provider, subject, user_id, issuer, raw_claims_json, linked_at
			) VALUES (?, ?, ?, ?, ?, ?)`,
			identity.Provider, identity.Subject, newUser.ID, identity.Issuer, rawJSON, identity.LinkedAt,
		); err != nil {
			return mapSQLiteErr(err)
		}
		result = newUser
		return nil
	})
	return result, err
}

func (s *SQLiteStore) CreateAuthSession(ctx context.Context, sess store.AuthSessionRecord) error {
	var rotated int
	if sess.Rotated {
		rotated = 1
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO local_auth_sessions (
			id, user_id, token_family_id, refresh_token_hash, device_id,
			device_name, client_kind, expires_at, revoked_at, rotated,
			replaced_by_session_id, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sess.ID, sess.UserID, sess.TokenFamilyID, sess.RefreshTokenHash, sess.DeviceID,
		sess.DeviceName, string(sess.ClientKind), sess.ExpiresAt, sess.RevokedAt, rotated,
		sess.ReplacedBySessionID, sess.CreatedAt,
	)
	return mapSQLiteErr(err)
}

func scanLocalSession(row interface{ Scan(...any) error }) (store.AuthSessionRecord, error) {
	var sess store.AuthSessionRecord
	var ck string
	var revoked sql.NullInt64
	var rotated int
	var replaced sql.NullString
	err := row.Scan(
		&sess.ID, &sess.UserID, &sess.TokenFamilyID, &sess.RefreshTokenHash, &sess.DeviceID,
		&sess.DeviceName, &ck, &sess.ExpiresAt, &revoked, &rotated, &replaced, &sess.CreatedAt,
	)
	if err != nil {
		return store.AuthSessionRecord{}, mapSQLiteErr(err)
	}
	sess.ClientKind = protocol.ClientKind(ck)
	sess.Rotated = rotated != 0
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

func (s *SQLiteStore) GetAuthSessionByID(ctx context.Context, sessionID string) (store.AuthSessionRecord, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, user_id, token_family_id, refresh_token_hash, device_id,
		       device_name, client_kind, expires_at, revoked_at, rotated,
		       replaced_by_session_id, created_at
		FROM local_auth_sessions WHERE id = ?`, sessionID)
	return scanLocalSession(row)
}

func (s *SQLiteStore) RotateAuthSession(ctx context.Context, oldRefreshTokenHash string, newSess store.AuthSessionRecord, now int64) (store.AuthSessionRecord, error) {
	var oldSess store.AuthSessionRecord
	var reusedDetected bool

	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		row := tx.QueryRowContext(ctx, `
			SELECT id, user_id, token_family_id, refresh_token_hash, device_id,
			       device_name, client_kind, expires_at, revoked_at, rotated,
			       replaced_by_session_id, created_at
			FROM local_auth_sessions WHERE refresh_token_hash = ?`, oldRefreshTokenHash)
		var scanErr error
		oldSess, scanErr = scanLocalSession(row)
		if scanErr != nil {
			if errors.Is(scanErr, store.ErrNotFound) {
				return store.ErrInvalidRefreshToken
			}
			return scanErr
		}

		if oldSess.Rotated || oldSess.RevokedAt != nil {
			// Refresh token replay: revoke entire token_family_id and COMMIT!
			if _, err := tx.ExecContext(ctx, `
				UPDATE local_auth_sessions
				SET revoked_at = COALESCE(revoked_at, ?)
				WHERE token_family_id = ? AND revoked_at IS NULL`,
				now, oldSess.TokenFamilyID,
			); err != nil {
				return mapSQLiteErr(err)
			}
			reusedDetected = true
			return nil
		}

		if oldSess.ExpiresAt < now {
			return store.ErrInvalidRefreshToken
		}

		if _, err := tx.ExecContext(ctx, `
			UPDATE local_auth_sessions
			SET rotated = 1, revoked_at = ?, replaced_by_session_id = ?
			WHERE id = ?`,
			now, newSess.ID, oldSess.ID,
		); err != nil {
			return mapSQLiteErr(err)
		}

		newSess.TokenFamilyID = oldSess.TokenFamilyID
		newSess.UserID = oldSess.UserID
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO local_auth_sessions (
				id, user_id, token_family_id, refresh_token_hash, device_id,
				device_name, client_kind, expires_at, revoked_at, rotated,
				replaced_by_session_id, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, NULL, ?)`,
			newSess.ID, newSess.UserID, newSess.TokenFamilyID, newSess.RefreshTokenHash, newSess.DeviceID,
			newSess.DeviceName, string(newSess.ClientKind), newSess.ExpiresAt, newSess.RevokedAt, newSess.CreatedAt,
		); err != nil {
			return mapSQLiteErr(err)
		}
		return nil
	})
	if err != nil {
		return store.AuthSessionRecord{}, err
	}
	if reusedDetected {
		return store.AuthSessionRecord{}, store.ErrRefreshTokenReused
	}
	return oldSess, nil
}

func (s *SQLiteStore) RevokeAuthSession(ctx context.Context, sessionID, refreshTokenHash string, now int64) error {
	if sessionID != "" {
		res, err := s.db.ExecContext(ctx, `
			UPDATE local_auth_sessions SET revoked_at = COALESCE(revoked_at, ?) WHERE id = ?`, now, sessionID)
		if err != nil {
			return mapSQLiteErr(err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrNotFound
		}
		return nil
	}
	if refreshTokenHash != "" {
		res, err := s.db.ExecContext(ctx, `
			UPDATE local_auth_sessions SET revoked_at = COALESCE(revoked_at, ?) WHERE refresh_token_hash = ?`, now, refreshTokenHash)
		if err != nil {
			return mapSQLiteErr(err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrNotFound
		}
		return nil
	}
	return store.ErrNotFound
}

func (s *SQLiteStore) SaveOIDCState(ctx context.Context, rec store.OIDCStateRecord) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO oidc_states (
			state, provider, code_challenge, code_challenge_method,
			redirect_uri, created_at, expires_at, consumed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.State, rec.Provider, rec.CodeChallenge, rec.CodeChallengeMethod,
		rec.RedirectURI, rec.CreatedAt, rec.ExpiresAt, rec.ConsumedAt,
	)
	return mapSQLiteErr(err)
}

func (s *SQLiteStore) ConsumeOIDCState(ctx context.Context, state, provider string, now int64) (store.OIDCStateRecord, error) {
	var rec store.OIDCStateRecord
	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		var consumed sql.NullInt64
		err := tx.QueryRowContext(ctx, `
			SELECT state, provider, code_challenge, code_challenge_method,
			       redirect_uri, created_at, expires_at, consumed_at
			FROM oidc_states WHERE state = ? AND provider = ?`, state, provider,
		).Scan(&rec.State, &rec.Provider, &rec.CodeChallenge, &rec.CodeChallengeMethod,
			&rec.RedirectURI, &rec.CreatedAt, &rec.ExpiresAt, &consumed)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return store.ErrInvalidState
			}
			return mapSQLiteErr(err)
		}
		if consumed.Valid || rec.ExpiresAt < now {
			return store.ErrInvalidState
		}
		if _, err := tx.ExecContext(ctx, `UPDATE oidc_states SET consumed_at = ? WHERE state = ?`, now, state); err != nil {
			return mapSQLiteErr(err)
		}
		rec.ConsumedAt = &now
		return nil
	})
	return rec, err
}

// --- InstanceStateStore ---

func (s *SQLiteStore) GetInstanceKV(ctx context.Context, key string) (string, error) {
	var val string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM instance_keys WHERE key = ?`, key).Scan(&val)
	if err != nil {
		return "", mapSQLiteErr(err)
	}
	return val, nil
}

func (s *SQLiteStore) SetInstanceKV(ctx context.Context, key, value string, now int64) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO instance_keys (key, value, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, now,
	)
	return mapSQLiteErr(err)
}

// --- HubStore (Official-only registry/public-directory endpoints return ErrUnsupportedMode on selfhost SQLiteStore;
// Friends & DMs are fully implemented in hub.go for selfhost SQLite persistence.) ---

func (s *SQLiteStore) RegisterChannel(context.Context, store.RegisteredChannelRecord) (store.RegisteredChannelRecord, error) {
	return store.RegisteredChannelRecord{}, store.ErrUnsupportedMode
}

func (s *SQLiteStore) GetRegisteredChannel(context.Context, string) (store.RegisteredChannelRecord, error) {
	return store.RegisteredChannelRecord{}, store.ErrUnsupportedMode
}

func (s *SQLiteStore) UpdateChannelHeartbeat(context.Context, string, string, int32, int32, int64) (store.RegisteredChannelRecord, error) {
	return store.RegisteredChannelRecord{}, store.ErrUnsupportedMode
}

func (s *SQLiteStore) EntitleRegisteredChannel(context.Context, string, protocol.PlanTier, int32, int32, bool, bool, int32, *int64, int64) (store.RegisteredChannelRecord, error) {
	return store.RegisteredChannelRecord{}, store.ErrUnsupportedMode
}

func (s *SQLiteStore) SearchPublicDirectory(context.Context, string, protocol.DirectoryKind, string, int) (store.PublicDirectoryResult, error) {
	return store.PublicDirectoryResult{}, store.ErrUnsupportedMode
}
