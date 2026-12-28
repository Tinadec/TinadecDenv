package pgstore_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/store/pgstore"
)

func openTestPGStore(t *testing.T) *pgstore.PGStore {
	t.Helper()
	ctx := context.Background()

	dsn := strings.TrimSpace(os.Getenv("DENV_PG_DSN"))
	if dsn == "" {
		dsn = startEphemeralWSLPostgres(t)
	}

	st, err := pgstore.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("pgstore.Open failed: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("pgstore.Migrate failed: %v", err)
	}
	return st
}

func appliedPGVersions(t *testing.T, ctx context.Context, st *pgstore.PGStore) []int {
	t.Helper()
	rows, err := st.Pool().Query(ctx, `SELECT version FROM schema_migrations ORDER BY version`)
	if err != nil {
		t.Fatalf("read schema_migrations failed: %v", err)
	}
	defer rows.Close()
	var versions []int
	for rows.Next() {
		var version int
		if err := rows.Scan(&version); err != nil {
			t.Fatalf("scan schema_migrations failed: %v", err)
		}
		versions = append(versions, version)
	}
	return versions
}

func pgTableCount(t *testing.T, ctx context.Context, st *pgstore.PGStore) int {
	t.Helper()
	var count int
	if err := st.Pool().QueryRow(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema = current_schema()`).Scan(&count); err != nil {
		t.Fatalf("count tables failed: %v", err)
	}
	return count
}

func TestMigrateRecordsVersionOnce(t *testing.T) {
	ctx := context.Background()
	st := openTestPGStore(t)

	wantVersions := []int{1, 2, 3, 4, 5}
	if versions := appliedPGVersions(t, ctx, st); !slices.Equal(versions, wantVersions) {
		t.Fatalf("expected versions %v to be recorded, got %v", wantVersions, versions)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("second Migrate failed: %v", err)
	}
	if versions := appliedPGVersions(t, ctx, st); !slices.Equal(versions, wantVersions) {
		t.Fatalf("second Migrate changed the recorded versions: %v", versions)
	}
}

func TestMigrateUpgradesUnversionedDatabaseInPlace(t *testing.T) {
	ctx := context.Background()
	st := openTestPGStore(t)

	// A database written before versions were tracked: every table is there, schema_migrations is not.
	for _, stmt := range []string{
		`CREATE TABLE keep_probe (id bigserial PRIMARY KEY, v text NOT NULL)`,
		`INSERT INTO keep_probe (v) VALUES ('x')`,
		`INSERT INTO users (id,handle,email,display_name,created_at,updated_at) VALUES ('usr_cursor','cursor','cursor@example.com','Cursor',1,1)`,
		`INSERT INTO conversations (id,channel_id,kind,title,created_by,created_at,updated_at) VALUES ('cnv_empty','chn_test','group','empty','usr_cursor',1,1)`,
		`INSERT INTO conversation_members (conversation_id,member_kind,member_id,read_seq,joined_at) VALUES ('cnv_empty','user','usr_cursor',999,1)`,
		`INSERT INTO dm_conversations (id,last_seq,created_at,updated_at) VALUES ('dmc_over',5,1,1), ('dmc_gap',5,1,1)`,
		`INSERT INTO dm_members (dm_id,user_id,read_seq,joined_at) VALUES ('dmc_over','usr_cursor',999,1), ('dmc_gap','usr_cursor',3,1)`,
	} {
		if _, err := st.Pool().Exec(ctx, stmt); err != nil {
			t.Fatalf("prepare unversioned database failed on %q: %v", stmt, err)
		}
	}
	tablesBefore := pgTableCount(t, ctx, st)
	if _, err := st.Pool().Exec(ctx, `DROP TABLE schema_migrations`); err != nil {
		t.Fatalf("drop schema_migrations failed: %v", err)
	}

	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate on an unversioned database failed: %v", err)
	}

	var value string
	if err := st.Pool().QueryRow(ctx, `SELECT v FROM keep_probe`).Scan(&value); err != nil || value != "x" {
		t.Fatalf("existing row lost: value=%q err=%v", value, err)
	}
	if tablesAfter := pgTableCount(t, ctx, st); tablesAfter != tablesBefore {
		t.Fatalf("table count changed: %d before, %d after re-migrating", tablesBefore, tablesAfter)
	}
	if versions := appliedPGVersions(t, ctx, st); !slices.Equal(versions, []int{1, 2, 3, 4, 5}) {
		t.Fatalf("unexpected versions for the upgraded database: %v", versions)
	}
	var empty, over, gap int64
	if err := st.Pool().QueryRow(ctx, `SELECT
		(SELECT read_seq FROM conversation_members WHERE conversation_id='cnv_empty'),
		(SELECT read_seq FROM dm_members WHERE dm_id='dmc_over'),
		(SELECT read_seq FROM dm_members WHERE dm_id='dmc_gap')`).Scan(&empty, &over, &gap); err != nil || empty != 0 || over != 5 || gap != 3 {
		t.Fatalf("read cursor repair: empty=%d over=%d gap=%d err=%v", empty, over, gap, err)
	}
}

func startEphemeralWSLPostgres(t *testing.T) string {
	t.Helper()

	const distro = "FedoraLinux-44"
	const dbName = "tinadec_denv_m2_test"

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate ephemeral tcp port failed: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	var rnd [6]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		t.Fatalf("rand.Read failed: %v", err)
	}
	dataDir := "/tmp/denv-m2-pg-" + hex.EncodeToString(rnd[:])

	if runtime.GOOS == "linux" {
		t.Cleanup(func() {
			cmd := exec.Command("sh", "-lc", fmt.Sprintf(
				`PG_CTL="$(command -v pg_ctl 2>/dev/null || ls /usr/lib/postgresql/*/bin/pg_ctl 2>/dev/null | head -n1)"; `+
					`PG_BIN="$(dirname "$PG_CTL")"; `+
					`if [ "$(id -u)" -eq 0 ]; then runuser -u postgres -- "$PG_BIN/pg_ctl" -D "%s" -m immediate stop >/dev/null 2>&1 || true; rm -rf "%s"; `+
					`else "$PG_BIN/pg_ctl" -D "%s" -m immediate stop >/dev/null 2>&1 || true; rm -rf "%s"; fi`,
				dataDir, dataDir, dataDir, dataDir,
			))
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Logf("Linux PG cleanup warning: %v (%s)", err, strings.TrimSpace(string(out)))
			}
		})
		linuxStart := fmt.Sprintf(
			`set -e; PG_CTL="$(command -v pg_ctl 2>/dev/null || ls /usr/lib/postgresql/*/bin/pg_ctl 2>/dev/null | head -n1)"; `+
				`if [ -z "$PG_CTL" ]; then echo "pg_ctl not found"; exit 1; fi; `+
				`PG_BIN="$(dirname "$PG_CTL")"; `+
				`rm -rf "%s" && mkdir -p "%s"; `+
				`if [ "$(id -u)" -eq 0 ]; then `+
				`  chown -R postgres:postgres "%s"; `+
				`  runuser -u postgres -- "$PG_BIN/initdb" -D "%s" --username=postgres --auth=trust --encoding=UTF8 --locale=C.UTF-8 >/dev/null; `+
				`  printf "listen_addresses = '127.0.0.1'\nport = %d\nmax_connections = 50\nunix_socket_directories = '%s'\n" | runuser -u postgres -- tee -a "%s/postgresql.conf" >/dev/null; `+
				`  printf "host all all 127.0.0.1/32 trust\nhost all all ::1/128 trust\n" | runuser -u postgres -- tee -a "%s/pg_hba.conf" >/dev/null; `+
				`  runuser -u postgres -- "$PG_BIN/pg_ctl" -D "%s" -l "%s/pg.log" -w start >/dev/null; `+
				`  runuser -u postgres -- "$PG_BIN/createdb" -h 127.0.0.1 -p %d -U postgres "%s"; `+
				`else `+
				`  "$PG_BIN/initdb" -D "%s" --username=postgres --auth=trust --encoding=UTF8 --locale=C.UTF-8 >/dev/null; `+
				`  printf "listen_addresses = '127.0.0.1'\nport = %d\nmax_connections = 50\nunix_socket_directories = '%s'\n" >> "%s/postgresql.conf"; `+
				`  printf "host all all 127.0.0.1/32 trust\nhost all all ::1/128 trust\n" >> "%s/pg_hba.conf"; `+
				`  "$PG_BIN/pg_ctl" -D "%s" -l "%s/pg.log" -w start >/dev/null; `+
				`  "$PG_BIN/createdb" -h 127.0.0.1 -p %d -U postgres "%s"; `+
				`fi`,
			dataDir, dataDir,
			dataDir, dataDir, port, dataDir, dataDir, dataDir, dataDir, dataDir, port, dbName,
			dataDir, port, dataDir, dataDir, dataDir, dataDir, dataDir, port, dbName,
		)
		if out, err := exec.Command("sh", "-lc", linuxStart).CombinedOutput(); err != nil {
			t.Fatalf("failed to start ephemeral Linux PostgreSQL: %v\noutput:\n%s", err, strings.TrimSpace(string(out)))
		}
		return fmt.Sprintf("postgres://postgres@127.0.0.1:%d/%s?sslmode=disable", port, dbName)
	}

	cleanupCmd := fmt.Sprintf(
		`runuser -u postgres -- pg_ctl -D "%s" -m immediate stop >/dev/null 2>&1 || true; rm -rf "%s"`,
		dataDir, dataDir,
	)
	t.Cleanup(func() {
		cmd := exec.Command("wsl", "-d", distro, "--", "sh", "-lc", cleanupCmd)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Logf("WSL PG cleanup warning: %v (%s)", err, strings.TrimSpace(string(out)))
		}
	})

	startScript := fmt.Sprintf(
		`rm -rf "%s" && mkdir -p "%s" && chown -R postgres:postgres "%s" && `+
			`runuser -u postgres -- initdb -D "%s" --username=postgres --auth=trust --encoding=UTF8 --locale=C.utf8 >/dev/null && `+
			`printf "listen_addresses = '*'\nport = %d\nmax_connections = 50\n" >> "%s/postgresql.conf" && `+
			`printf "host all all 127.0.0.1/32 trust\nhost all all ::1/128 trust\nhost all all 192.168.0.0/16 trust\nhost all all 172.16.0.0/12 trust\nhost all all 10.0.0.0/8 trust\n" >> "%s/pg_hba.conf" && `+
			`runuser -u postgres -- pg_ctl -D "%s" -l "%s/pg.log" -w start >/dev/null && `+
			`runuser -u postgres -- createdb -h 127.0.0.1 -p %d -U postgres "%s"`,
		dataDir, dataDir, dataDir,
		dataDir,
		port, dataDir,
		dataDir,
		dataDir, dataDir,
		port, dbName,
	)

	startOut, err := exec.Command("wsl", "-d", distro, "--", "sh", "-lc", startScript).CombinedOutput()
	if err != nil {
		t.Fatalf("failed to start ephemeral WSL2 PG 18.6 in %s: %v\noutput:\n%s", distro, err, strings.TrimSpace(string(startOut)))
	}

	host := "127.0.0.1"
	if !canTCPConnect(host, port) {
		cmd := exec.Command("wsl", "-d", distro, "--", "sh", "-lc", "ip -4 -o addr show dev eth0")
		ipOut, ipErr := cmd.Output()
		eth0IP := parseIPv4FromIPAddr(string(ipOut))
		if ipErr != nil || eth0IP == "" || !canTCPConnect(eth0IP, port) {
			t.Fatalf("WSL2 PG 18.6 unreachable on 127.0.0.1:%d and eth0 (%q, raw=%q): %v", port, eth0IP, strings.TrimSpace(string(ipOut)), ipErr)
		}
		host = eth0IP
	}

	return fmt.Sprintf("postgres://postgres@%s:%d/%s?sslmode=disable", host, port, dbName)
}

func parseIPv4FromIPAddr(out string) string {
	// Expected format: "2: eth0    inet 192.168.111.141/20 brd ..."
	fields := strings.Fields(out)
	for i := 0; i+1 < len(fields); i++ {
		if fields[i] == "inet" {
			ip := strings.SplitN(fields[i+1], "/", 2)[0]
			if net.ParseIP(ip) != nil {
				return ip
			}
		}
	}
	return ""
}

func canTCPConnect(host string, port int) bool {
	c, err := net.DialTimeout("tcp", fmt.Sprintf("%s:%d", host, port), 1500*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

func TestPGStoreLiveIntegration(t *testing.T) {
	ctx := context.Background()
	st := openTestPGStore(t)

	if st.Mode() != protocol.HostModeOfficialCloud {
		t.Fatalf("expected HostModeOfficialCloud, got %s", st.Mode())
	}

	// Idempotent re-migrate
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("second Migrate failed: %v", err)
	}

	now := int64(1795762800000)

	// 1. Users, SSO identity, and AuthSession refresh family revocation
	uA := protocol.NewID(protocol.IdPrefixUser)
	uB := protocol.NewID(protocol.IdPrefixUser)
	if uA > uB {
		uA, uB = uB, uA // ensure deterministic testing
	}
	if _, err := st.CreateUser(ctx, store.UserRecord{
		ID: uA, Handle: "alice_pg", Email: "alice@pg.test", PasswordHash: "h1", DisplayName: "Alice PG", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateUser A failed: %v", err)
	}
	if _, err := st.CreateUser(ctx, store.UserRecord{
		ID: uB, Handle: "bob_pg", Email: "bob@pg.test", PasswordHash: "h2", DisplayName: "Bob PG", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateUser B failed: %v", err)
	}

	uSSO, err := st.UpsertSSOIdentity(ctx, store.SSOIdentityRecord{
		Provider: "monaca", Subject: "sub_1", Issuer: "https://monaca.test", LinkedAt: now,
	}, store.UserRecord{
		ID: protocol.NewID(protocol.IdPrefixUser), Handle: "sso_user", Email: "sso@pg.test", DisplayName: "SSO User", CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		t.Fatalf("UpsertSSOIdentity 1 failed: %v", err)
	}
	uSSO2, err := st.UpsertSSOIdentity(ctx, store.SSOIdentityRecord{
		Provider: "monaca", Subject: "sub_1", Issuer: "https://monaca.test", LinkedAt: now + 10,
	}, store.UserRecord{
		ID: protocol.NewID(protocol.IdPrefixUser), Handle: "sso_dup", Email: "sso_dup@pg.test", DisplayName: "Dup", CreatedAt: now, UpdatedAt: now,
	})
	if err != nil || uSSO2.ID != uSSO.ID {
		t.Fatalf("UpsertSSOIdentity 2 must return same user: got %s vs %s err=%v", uSSO2.ID, uSSO.ID, err)
	}

	if err := st.SaveOIDCState(ctx, store.OIDCStateRecord{
		State: "st_1", Provider: "monaca", CodeChallenge: "cc_1", CodeChallengeMethod: "S256", CreatedAt: now, ExpiresAt: now + 60000,
	}); err != nil {
		t.Fatalf("SaveOIDCState failed: %v", err)
	}
	if _, err := st.ConsumeOIDCState(ctx, "st_1", "monaca", now+1000); err != nil {
		t.Fatalf("ConsumeOIDCState 1 failed: %v", err)
	}
	if _, err := st.ConsumeOIDCState(ctx, "st_1", "monaca", now+1001); !errors.Is(err, store.ErrInvalidState) {
		t.Fatalf("expected ErrInvalidState on 2nd consume, got %v", err)
	}

	if err := st.CreateAuthSession(ctx, store.AuthSessionRecord{
		ID: "ses_pg1", UserID: uA, TokenFamilyID: "fam_pg", RefreshTokenHash: "pg_r1",
		DeviceID: "dev_pg", DeviceName: "Win", ClientKind: protocol.ClientKindMygoDesktop, ExpiresAt: now + 86400_000, CreatedAt: now,
	}); err != nil {
		t.Fatalf("CreateAuthSession failed: %v", err)
	}
	if _, err := st.RotateAuthSession(ctx, "pg_r1", store.AuthSessionRecord{
		ID: "ses_pg2", RefreshTokenHash: "pg_r2", DeviceID: "dev_pg", DeviceName: "Win", ClientKind: protocol.ClientKindMygoDesktop, ExpiresAt: now + 86400_000, CreatedAt: now + 10,
	}, now+10); err != nil {
		t.Fatalf("RotateAuthSession R1->R2 failed: %v", err)
	}
	if _, err := st.RotateAuthSession(ctx, "pg_r1", store.AuthSessionRecord{
		ID: "ses_pg3", RefreshTokenHash: "pg_r3", DeviceID: "dev_pg", DeviceName: "Win", ClientKind: protocol.ClientKindMygoDesktop, ExpiresAt: now + 86400_000, CreatedAt: now + 20,
	}, now+20); !errors.Is(err, store.ErrRefreshTokenReused) {
		t.Fatalf("expected ErrRefreshTokenReused on R1 replay, got %v", err)
	}
	if _, err := st.RotateAuthSession(ctx, "pg_r2", store.AuthSessionRecord{
		ID: "ses_pg4", RefreshTokenHash: "pg_r4", DeviceID: "dev_pg", DeviceName: "Win", ClientKind: protocol.ClientKindMygoDesktop, ExpiresAt: now + 86400_000, CreatedAt: now + 30,
	}, now+30); !errors.Is(err, store.ErrRefreshTokenReused) {
		t.Fatalf("expected R2 revoked in family, got %v", err)
	}

	// 2. Friendships CHECK (user_a_id < user_b_id), reverse dedup, block & DM 16KB limit
	if _, _, err := st.CreateOrDedupFriendRequest(ctx, uA, uA, protocol.NewID(protocol.IdPrefixRequest), now); !errors.Is(err, store.ErrCannotFriendSelf) {
		t.Fatalf("expected ErrCannotFriendSelf, got %v", err)
	}
	fr1, dedup1, err := st.CreateOrDedupFriendRequest(ctx, uB, uA, protocol.NewID(protocol.IdPrefixRequest), now)
	if err != nil || dedup1 {
		t.Fatalf("CreateOrDedupFriendRequest 1 failed: dedup=%v err=%v", dedup1, err)
	}
	// Reverse request A -> B dedups to same row
	fr2, dedup2, err := st.CreateOrDedupFriendRequest(ctx, uA, uB, protocol.NewID(protocol.IdPrefixRequest), now+5)
	if err != nil || !dedup2 || fr2.ID != fr1.ID {
		t.Fatalf("reverse friend request dedup failed: fr2=%+v dedup=%v err=%v", fr2, dedup2, err)
	}
	if _, err := st.UpdateFriendRequest(ctx, fr1.ID, uA, protocol.FriendRequestActionAccept, now+10); err != nil {
		t.Fatalf("accept friend failed: %v", err)
	}

	dm1, dmDup1, err := st.CreateDmConversationIdempotent(ctx, protocol.DmKindDirect, []string{uA, uB}, protocol.NewID(protocol.IdPrefixDMConversation), now)
	if err != nil || dmDup1 {
		t.Fatalf("CreateDmConversation 1 failed: dup=%v err=%v", dmDup1, err)
	}
	dm2, dmDup2, err := st.CreateDmConversationIdempotent(ctx, protocol.DmKindDirect, []string{uB, uA}, protocol.NewID(protocol.IdPrefixDMConversation), now+1)
	if err != nil || !dmDup2 || dm2.ID != dm1.ID {
		t.Fatalf("CreateDmConversation reverse pair_key failed: dup=%v id1=%s id2=%s err=%v", dmDup2, dm1.ID, dm2.ID, err)
	}

	// 16384 B succeeds, 16385 B fails with ErrPayloadTooLarge
	// `{"text":"` (9) + `"}` (2) = 11 bytes overhead -> 16373 'a' = 16384 B, 16374 'a' = 16385 B
	exactText, _ := json.Marshal(strings.Repeat("a", 16373))
	if _, _, err := st.InsertDmMessageIdempotent(ctx, store.DMMessageRecord{
		ID: protocol.NewID(protocol.IdPrefixDMMessage), DMID: dm1.ID, SenderID: uA, ClientMsgID: "dm_exact",
		Kind: protocol.DmMessageKindText, BodyJSON: map[string]json.RawMessage{"text": exactText}, CreatedAt: now,
	}); err != nil {
		t.Fatalf("16384B DM insert failed: %v", err)
	}
	overText, _ := json.Marshal(strings.Repeat("a", 16374))
	if _, _, err := st.InsertDmMessageIdempotent(ctx, store.DMMessageRecord{
		ID: protocol.NewID(protocol.IdPrefixDMMessage), DMID: dm1.ID, SenderID: uA, ClientMsgID: "dm_over",
		Kind: protocol.DmMessageKindText, BodyJSON: map[string]json.RawMessage{"text": overText}, CreatedAt: now + 1,
	}); !errors.Is(err, store.ErrPayloadTooLarge) {
		t.Fatalf("expected ErrPayloadTooLarge on 16385B DM, got %v", err)
	}

	assertRead := func(user string, requested, want int64) {
		t.Helper()
		if got, err := st.UpdateDmReadAck(ctx, dm1.ID, user, requested); err != nil || got != want {
			t.Fatalf("DM read %s requested=%d: got %d want %d, err=%v", user, requested, got, want, err)
		}
	}
	assertRead(uA, 0, 1)
	assertRead(uB, 0, 0)
	reply := store.DMMessageRecord{
		ID: protocol.NewID(protocol.IdPrefixDMMessage), DMID: dm1.ID, SenderID: uB, ClientMsgID: "reply",
		Kind: protocol.DmMessageKindText, BodyJSON: map[string]json.RawMessage{"text": json.RawMessage(`"reply"`)}, CreatedAt: now + 2,
	}
	for _, replay := range []bool{false, true} {
		if msg, dup, err := st.InsertDmMessageIdempotent(ctx, reply); err != nil || dup != replay || msg.Seq != 2 {
			t.Fatalf("DM reply: got seq=%d dup=%v err=%v", msg.Seq, dup, err)
		}
		assertRead(uB, 0, 0) // own reply cannot acknowledge the unread first message
	}
	assertRead(uB, 999, 2)
	assertRead(uB, 1, 2)
	assertRead(uA, 0, 1)

	// Block prevents new direct DM & friend request
	if _, err := st.UpdateFriendRequest(ctx, fr1.ID, uB, protocol.FriendRequestActionBlock, now+20); err != nil {
		t.Fatalf("block failed: %v", err)
	}
	if _, _, err := st.CreateOrDedupFriendRequest(ctx, uA, uB, protocol.NewID(protocol.IdPrefixRequest), now+25); !errors.Is(err, store.ErrUserBlocked) {
		t.Fatalf("expected ErrUserBlocked, got %v", err)
	}

	// 3. Multi-channel isolation + GIN & CJK ILIKE FTS + Work DAG cycle guard
	chnA := protocol.NewID(protocol.IdPrefixChannel)
	chnB := protocol.NewID(protocol.IdPrefixChannel)
	if _, err := st.CreateChannelSingleton(ctx, store.CreateSingletonChannelParams{
		Channel:     store.ChannelRecord{ID: chnA, Name: "Cloud A", OwnerUserID: uA, CreatedAt: now, UpdatedAt: now},
		OwnerMember: store.ChannelMemberRecord{UserID: uA, Handle: "alice_pg", DisplayName: "Alice PG"},
	}); err != nil {
		t.Fatalf("CreateChannel chnA failed: %v", err)
	}
	if _, err := st.CreateChannelSingleton(ctx, store.CreateSingletonChannelParams{
		Channel:     store.ChannelRecord{ID: chnB, Name: "Cloud B", OwnerUserID: uB, CreatedAt: now, UpdatedAt: now},
		OwnerMember: store.ChannelMemberRecord{UserID: uB, Handle: "bob_pg", DisplayName: "Bob PG"},
	}); err != nil {
		t.Fatalf("CreateChannel chnB failed: %v", err)
	}

	convsA, err := st.ListConversations(ctx, chnA, uA)
	if err != nil || len(convsA) != 1 {
		t.Fatalf("expected 1 conv in chnA, got %d err=%v", len(convsA), err)
	}
	convsB, err := st.ListConversations(ctx, chnB, uB)
	if err != nil || len(convsB) != 1 {
		t.Fatalf("expected 1 conv in chnB, got %d err=%v", len(convsB), err)
	}

	msgA1 := protocol.NewID(protocol.IdPrefixMessage)
	msgA2 := protocol.NewID(protocol.IdPrefixMessage)
	dispatch := protocol.AgentDispatchDto{ID: protocol.NewID("adp_"), TargetID: "helper", Runtime: store.RuntimeOffice, ExecutionID: store.NewExecutionID(store.RuntimeOffice)}
	if _, _, err := st.InsertMessageIdempotent(ctx, store.MessageRecord{
		ID: msgA1, ChannelID: chnA, ConversationID: convsA[0].ID, SenderKind: protocol.MessageSenderKindUser,
		Dispatches: []store.Dispatch{{AgentDispatchDto: dispatch}},
		SenderID:   uA, ClientMsgID: "a1", Kind: protocol.MessageKindText, BodyText: "PostgreSQL GIN index search", CreatedAt: now,
	}, nil); err != nil {
		t.Fatalf("insert msgA1 failed: %v", err)
	}
	t.Run("persistent dispatch", func(t *testing.T) {
		q := st.Dispatches()
		if policy, err := q.Policy(ctx, convsA[0]); err != nil || policy.SpaceID != chnA {
			t.Fatalf("policy: %+v %v", policy, err)
		}
		d, err := q.Claim(ctx, dispatch.ID, now)
		if err != nil || d.MessageID != msgA1 || d.Attempts != 1 {
			t.Fatalf("claim: %+v %v", d, err)
		}
		if _, err := q.Claim(ctx, dispatch.ID, now); err == nil {
			t.Fatal("duplicate claim")
		}
		if err := q.ReserveOffice(ctx, d.ExecutionID, now); err != nil {
			t.Fatal(err)
		}
		if err := q.SweepOffice(ctx, []string{d.ExecutionID}, now+70000); err != nil {
			t.Fatal(err)
		}
		items, err := q.List(ctx, chnA, msgA1)
		if err != nil || len(items) != 1 || items[0].Status != "queued" {
			t.Fatalf("live lease: %+v %v", items, err)
		}
		if err := q.SweepOffice(ctx, nil, now+140000); err != nil {
			t.Fatal(err)
		}
		items, err = q.List(ctx, chnA, msgA1)
		if err != nil || len(items) != 1 || items[0].ErrorCode != "office_interrupted" {
			t.Fatalf("lost lease: %+v %v", items, err)
		}
		if err := q.Retry(ctx, items[0], now+140001); err != nil {
			t.Fatal(err)
		}
		if err := q.Retry(ctx, items[0], now+140001); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("stale retry: %v", err)
		}
	})
	if _, _, err := st.InsertMessageIdempotent(ctx, store.MessageRecord{
		ID: msgA2, ChannelID: chnA, ConversationID: convsA[0].ID, SenderKind: protocol.MessageSenderKindUser,
		SenderID: uA, ClientMsgID: "a2", Kind: protocol.MessageKindText, BodyText: "中文消息测试隔离验证", CreatedAt: now + 1,
	}, nil); err != nil {
		t.Fatalf("insert msgA2 failed: %v", err)
	}
	if _, _, err := st.InsertMessageIdempotent(ctx, store.MessageRecord{
		ID: protocol.NewID(protocol.IdPrefixMessage), ChannelID: chnB, ConversationID: convsB[0].ID, SenderKind: protocol.MessageSenderKindUser,
		SenderID: uB, ClientMsgID: "b1", Kind: protocol.MessageKindText, BodyText: "PostgreSQL channel B only", CreatedAt: now,
	}, nil); err != nil {
		t.Fatalf("insert msgB1 failed: %v", err)
	}

	hitsA, err := st.SearchMessages(ctx, store.SearchQuery{ChannelID: chnA, Query: "PostgreSQL"})
	if err != nil || len(hitsA) != 1 || hitsA[0].ID != msgA1 {
		t.Fatalf("expected strict channel isolation for chnA GIN search, got %+v err=%v", hitsA, err)
	}
	cjkHitsA, err := st.SearchMessages(ctx, store.SearchQuery{ChannelID: chnA, Query: "中文消息"})
	if err != nil || len(cjkHitsA) != 1 || cjkHitsA[0].ID != msgA2 {
		t.Fatalf("expected 1 CJK ILIKE hit in chnA, got %+v err=%v", cjkHitsA, err)
	}
	cjkHitsB, err := st.SearchMessages(ctx, store.SearchQuery{ChannelID: chnB, Query: "中文消息"})
	if err != nil || len(cjkHitsB) != 0 {
		t.Fatalf("expected 0 CJK hits in chnB, got %d err=%v", len(cjkHitsB), err)
	}

	// Recalled message excluded from GIN search
	if _, err := st.RecallMessage(ctx, chnA, msgA1, now+50); err != nil {
		t.Fatalf("RecallMessage PG failed: %v", err)
	}
	hitsAAfterRecall, err := st.SearchMessages(ctx, store.SearchQuery{ChannelID: chnA, Query: "PostgreSQL"})
	if err != nil || len(hitsAAfterRecall) != 0 {
		t.Fatalf("expected recalled message excluded in PG search, got %d err=%v", len(hitsAAfterRecall), err)
	}

	// DAG cycle guard in PG
	w1, _ := st.CreateWorkItemSequential(ctx, store.WorkItemRecord{ID: protocol.NewID(protocol.IdPrefixWorkItem), ChannelID: chnA, Title: "W1", CreatedBy: uA, CreatedAt: now, UpdatedAt: now})
	w2, _ := st.CreateWorkItemSequential(ctx, store.WorkItemRecord{ID: protocol.NewID(protocol.IdPrefixWorkItem), ChannelID: chnA, Title: "W2", CreatedBy: uA, CreatedAt: now, UpdatedAt: now})
	w3, _ := st.CreateWorkItemSequential(ctx, store.WorkItemRecord{ID: protocol.NewID(protocol.IdPrefixWorkItem), ChannelID: chnA, Title: "W3", CreatedBy: uA, CreatedAt: now, UpdatedAt: now})
	if _, err := st.CreateWorkDependencyChecked(ctx, store.WorkDependencyRecord{
		ID: protocol.NewID(protocol.IdPrefixWorkDependency), ChannelID: chnA, PredecessorID: w1.ID, SuccessorID: w2.ID, CreatedAt: now,
	}); err != nil {
		t.Fatalf("PG dep w1->w2 failed: %v", err)
	}
	if _, err := st.CreateWorkDependencyChecked(ctx, store.WorkDependencyRecord{
		ID: protocol.NewID(protocol.IdPrefixWorkDependency), ChannelID: chnA, PredecessorID: w2.ID, SuccessorID: w3.ID, CreatedAt: now,
	}); err != nil {
		t.Fatalf("PG dep w2->w3 failed: %v", err)
	}
	if _, err := st.CreateWorkDependencyChecked(ctx, store.WorkDependencyRecord{
		ID: protocol.NewID(protocol.IdPrefixWorkDependency), ChannelID: chnA, PredecessorID: w3.ID, SuccessorID: w1.ID, CreatedAt: now,
	}); !errors.Is(err, store.ErrDependencyCycle) {
		t.Fatalf("expected ErrDependencyCycle in PG, got %v", err)
	}

	// 4. Unclaimed channel (OwnerUserID == "") + JoinChannelWithQuotaCheck atomic owner claim & concurrency parity
	chnUnclaimed := protocol.NewID(protocol.IdPrefixChannel)
	createdUnclaimed, err := st.CreateChannelSingleton(ctx, store.CreateSingletonChannelParams{
		Channel:               store.ChannelRecord{ID: chnUnclaimed, Name: "PG Unclaimed", OwnerUserID: "", CreatedAt: now, UpdatedAt: now},
		DefaultConversationID: protocol.NewID(protocol.IdPrefixConversation),
		DefaultConversation:   "General",
	})
	if err != nil {
		t.Fatalf("CreateChannelSingleton unclaimed failed: %v", err)
	}
	if createdUnclaimed.OwnerUserID != "" {
		t.Fatalf("expected empty OwnerUserID on unclaimed channel, got %q", createdUnclaimed.OwnerUserID)
	}
	if cnt, err := st.CountChannelMembers(ctx, chnUnclaimed); err != nil || cnt != 0 {
		t.Fatalf("expected 0 members on unclaimed channel, got cnt=%d err=%v", cnt, err)
	}

	const pgRacers = 5
	racerIDs := make([]string, pgRacers)
	for i := 0; i < pgRacers; i++ {
		racerIDs[i] = protocol.NewID(protocol.IdPrefixUser)
		if _, err := st.CreateUser(ctx, store.UserRecord{
			ID: racerIDs[i], Handle: fmt.Sprintf("pg_racer_%d", i), Email: fmt.Sprintf("pg_racer_%d@pg.test", i),
			PasswordHash: "h", DisplayName: fmt.Sprintf("PG Racer %d", i), CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatalf("CreateUser racer_%d: %v", i, err)
		}
	}

	var pgWg sync.WaitGroup
	joinErrs := make([]error, pgRacers)
	for i := 0; i < pgRacers; i++ {
		pgWg.Add(1)
		go func(idx int) {
			defer pgWg.Done()
			_, _, joinErrs[idx] = st.JoinChannelWithQuotaCheck(ctx, chnUnclaimed, "", store.ChannelMemberRecord{
				UserID:      racerIDs[idx],
				Handle:      fmt.Sprintf("pg_racer_%d", idx),
				DisplayName: fmt.Sprintf("PG Racer %d", idx),
				BaseRole:    protocol.BaseRoleMember,
			}, 10, now+int64(idx))
		}(i)
	}
	pgWg.Wait()
	for i, jErr := range joinErrs {
		if jErr != nil {
			t.Fatalf("PG JoinChannelWithQuotaCheck racer_%d failed: %v", i, jErr)
		}
	}
	pgCh, err := st.GetChannel(ctx, chnUnclaimed)
	if err != nil || pgCh.OwnerUserID == "" {
		t.Fatalf("expected PG channel OwnerUserID claimed, got ch=%+v err=%v", pgCh, err)
	}
	pgMembers, err := st.ListChannelMembers(ctx, chnUnclaimed)
	if err != nil || len(pgMembers) != pgRacers {
		t.Fatalf("expected %d PG members, got %d err=%v", pgRacers, len(pgMembers), err)
	}
	pgOwnerCount := 0
	for _, m := range pgMembers {
		if m.BaseRole == protocol.BaseRoleOwner {
			pgOwnerCount++
			if m.UserID != pgCh.OwnerUserID {
				t.Fatalf("PG owner member %s != channel OwnerUserID %s", m.UserID, pgCh.OwnerUserID)
			}
		} else if m.BaseRole != protocol.BaseRoleMember {
			t.Fatalf("unexpected PG role %s", m.BaseRole)
		}
	}
	if pgOwnerCount != 1 {
		t.Fatalf("expected exactly 1 PG BaseRoleOwner, got %d", pgOwnerCount)
	}
}

type pgConversationFixture struct {
	st  *pgstore.PGStore
	now int64
}

func (f pgConversationFixture) newUser(tt *testing.T, label string, state protocol.UserState) store.UserRecord {
	tt.Helper()
	id := protocol.NewID(protocol.IdPrefixUser)
	u, err := f.st.CreateUser(tt.Context(), store.UserRecord{
		ID:          id,
		Handle:      label + "_" + strings.ReplaceAll(strings.TrimPrefix(id, protocol.IdPrefixUser), "-", ""),
		Email:       id + "@pg-admission.test",
		DisplayName: label,
		State:       state,
		CreatedAt:   f.now,
		UpdatedAt:   f.now,
	})
	if err != nil {
		tt.Fatalf("CreateUser %s failed: %v", label, err)
	}
	return u
}

func (f pgConversationFixture) newChannel(tt *testing.T, owner store.UserRecord, name string) store.ChannelRecord {
	tt.Helper()
	ch, err := f.st.CreateChannelSingleton(tt.Context(), store.CreateSingletonChannelParams{
		Channel: store.ChannelRecord{
			ID:          protocol.NewID(protocol.IdPrefixChannel),
			Name:        name,
			OwnerUserID: owner.ID,
			CreatedAt:   f.now,
			UpdatedAt:   f.now,
		},
		OwnerMember: store.ChannelMemberRecord{
			UserID:      owner.ID,
			Handle:      owner.Handle,
			DisplayName: owner.DisplayName,
			BaseRole:    protocol.BaseRoleOwner,
		},
	})
	if err != nil {
		tt.Fatalf("CreateChannelSingleton %s failed: %v", name, err)
	}
	return ch
}

func (f pgConversationFixture) joinChannel(tt *testing.T, channelID string, u store.UserRecord, role protocol.BaseRole) {
	tt.Helper()
	if _, _, err := f.st.JoinChannelWithQuotaCheck(tt.Context(), channelID, "", store.ChannelMemberRecord{
		UserID:      u.ID,
		Handle:      u.Handle,
		DisplayName: u.DisplayName,
		BaseRole:    role,
	}, 50, f.now); err != nil {
		tt.Fatalf("JoinChannelWithQuotaCheck %s failed: %v", u.Handle, err)
	}
}

func TestPGConversationDeletions(t *testing.T) {
	ctx := t.Context()
	// Reconstruct v4 only in a disposable schema, even on a shared test database.
	parent := openTestPGStore(t).Pool()
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	schema := "deletions_" + hex.EncodeToString(suffix[:])
	if _, err := parent.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := parent.Exec(context.Background(), `DROP SCHEMA `+schema+` CASCADE`); err != nil {
			t.Error(err)
		}
	})
	cfg := parent.Config()
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	st := pgstore.NewFromPool(pool)
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	db := st.SocialSQLDB()
	for _, stmt := range []string{
		`DROP TABLE conversation_deletions`,
		`DELETE FROM schema_migrations WHERE version = 5`,
		`INSERT INTO channel_members (channel_id,user_id,handle,display_name,base_role,joined_at,updated_at) VALUES
			('ch','admin','a','A','admin',1,1), ('ch','reader','r','R','member',1,1),
			('ch','allowed','g','G','guest',1,1), ('ch','revoked','x','X','guest',1,1),
			('ch','outsider','o','O','member',1,1), ('other','other_admin','z','Z','owner',1,1)`,
		`INSERT INTO conversations (id,channel_id,kind,title,visibility,created_by,created_at,updated_at) VALUES
			('room','ch','group','Room','private','admin',1,1), ('dm','ch','member_dm','DM','members','admin',1,1)`,
		`INSERT INTO conversation_members (conversation_id,member_kind,member_id,joined_at) VALUES
			('room','user','reader',1), ('room','user','revoked',1), ('room','agent','outsider',1)`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if versions := appliedPGVersions(t, ctx, st); !slices.Equal(versions, []int{1, 2, 3, 4, 5}) {
		t.Fatalf("upgrading v4 recorded %v", versions)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(store.InsertGuestGrant, "grant1", "ch", "allowed", "conversation", "room", "admin", 1)
	exec(store.InsertGuestGrant, "grant2", "other", "revoked", "conversation", "room", "other_admin", 1)
	exec(store.InsertConversationDeletions, "ch", "dm")
	exec(store.InsertConversationDeletions, "ch", "room")
	exec(`DELETE FROM permission_grants WHERE channel_id='ch' AND resource_id='room'`)
	exec(`DELETE FROM conversations WHERE channel_id='ch' AND id='room'`)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := db.QueryRowContext(ctx, `SELECT string_agg(channel_id || ':' || user_id || ':' || conversation_id, ',' ORDER BY user_id)
		FROM conversation_deletions`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "ch:admin:room,ch:allowed:room,ch:reader:room" {
		t.Fatalf("unexpected deletion audience: %s", got)
	}
}

func TestPGConversationState(t *testing.T) {
	ctx := t.Context()
	st := openTestPGStore(t)
	const now int64 = 1795762800000
	f := pgConversationFixture{st: st, now: now}
	owner := f.newUser(t, "state_owner", protocol.UserStateActive)
	channel := f.newChannel(t, owner, "Conversation state")
	peer := f.newUser(t, "state_peer", protocol.UserStateActive)
	f.joinChannel(t, channel.ID, peer, protocol.BaseRoleMember)
	const user = protocol.PrincipalKindUser
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	exec := func(q string, args ...any) {
		t.Helper()
		res, err := st.Pool().Exec(ctx, q, args...)
		check(err)
		if res.RowsAffected() != 1 {
			t.Fatalf("expected one fixture row, got %d", res.RowsAffected())
		}
	}
	makeGroup := func(vis protocol.ConversationVisibility) string {
		t.Helper()
		id := protocol.NewID(protocol.IdPrefixConversation)
		members := []store.ConversationMemberRecord{{MemberID: owner.ID, MemberKind: user, Role: "owner", JoinedAt: now}}
		if vis == protocol.ConversationVisibilityPrivate {
			members = append(members, store.ConversationMemberRecord{MemberID: peer.ID, MemberKind: user, Role: "member", JoinedAt: now})
		}
		_, err := st.CreateConversation(ctx, store.ConversationRecord{
			ID: id, ChannelID: channel.ID, Kind: protocol.ConversationKindGroup, Title: "State",
			Visibility: vis, CreatedBy: owner.ID, CreatedAt: now, UpdatedAt: now,
		}, members)
		check(err)
		exec(`UPDATE conversations SET last_seq = 6 WHERE id = $1`, id)
		return id
	}
	writes := []struct {
		name  string
		apply func(string) error
	}{
		{"read", func(id string) error { return st.UpdateReadAck(ctx, id, user, peer.ID, 3) }},
		{"pin", func(id string) error { return st.SetConversationPinned(ctx, id, user, peer.ID, true, now) }},
		{"mute", func(id string) error { return st.SetConversationNotificationPref(ctx, id, user, peer.ID, "muted", now) }},
	}
	id := makeGroup(protocol.ConversationVisibilityPrivate)
	exec(`UPDATE conversation_members SET mention_unread = 2 WHERE conversation_id = $1 AND member_id = $2`, id, peer.ID)
	for _, w := range writes {
		check(w.apply(id))
	}
	check(st.UpdateReadAck(ctx, id, user, peer.ID, 1))
	var read int64
	var pinned, muted, mentions int
	var pref string
	check(st.Pool().QueryRow(ctx, `SELECT read_seq, pinned, muted, mention_unread, notification_pref FROM conversation_members
		WHERE conversation_id = $1 AND member_kind = 'user' AND member_id = $2`, id, peer.ID).Scan(&read, &pinned, &muted, &mentions, &pref))
	if read != 3 || pinned != 1 || muted != 1 || mentions != 0 || pref != "muted" {
		t.Fatalf("peer: read=%d pinned=%d muted=%d mentions=%d pref=%q", read, pinned, muted, mentions, pref)
	}
	other, err := st.GetConversation(ctx, channel.ID, id, owner.ID)
	if err != nil || other.ReadSeq != 0 || other.Pinned || other.Muted {
		t.Fatalf("owner inherited peer state: %+v %v", other, err)
	}
	exec(`DELETE FROM conversation_members WHERE conversation_id = $1 AND member_kind = 'user' AND member_id = $2`, id, peer.ID)
	for _, w := range writes {
		t.Run(w.name+" after removal", func(t *testing.T) {
			if err := w.apply(id); !errors.Is(err, store.ErrConversationMemberDenied) {
				t.Fatalf("late write: %v", err)
			}
			if ok, err := st.IsConversationMember(ctx, id, user, peer.ID); err != nil || ok {
				t.Fatalf("membership restored: %t %v", ok, err)
			}
		})
		t.Run(w.name+" first public write", func(t *testing.T) {
			pub := makeGroup(protocol.ConversationVisibilityMembers)
			if ok, err := st.IsConversationMember(ctx, pub, user, peer.ID); err != nil || ok {
				t.Fatalf("expected unseeded public reader: %t %v", ok, err)
			}
			if err := w.apply(pub); err != nil {
				t.Fatal(err)
			}
			c, err := st.GetConversation(ctx, channel.ID, pub, peer.ID)
			var wantRead int64
			if w.name == "read" {
				wantRead = 3
			}
			if err != nil || c.ReadSeq != wantRead || c.Pinned != (w.name == "pin") || c.Muted != (w.name == "mute") {
				t.Fatalf("first %s write: %+v %v", w.name, c, err)
			}
		})
	}
	guest := f.newUser(t, "state_guest", protocol.UserStateActive)
	f.joinChannel(t, channel.ID, guest, protocol.BaseRoleGuest)
	set := func(ids ...string) (store.GuestVisibilityUpdate, error) {
		return st.ReplaceGuestVisibility(ctx, channel.ID, guest.ID, ids, nil, nil, owner.ID, now)
	}
	change, err := set(id, id)
	check(err)
	if !slices.Equal(change.Added, []string{id}) || len(change.Removed) != 0 {
		t.Fatalf("grant delta: %+v", change)
	}
	check(st.SetConversationPinned(ctx, id, user, guest.ID, true, now))
	exec(`UPDATE conversations SET archived = 1 WHERE id = $1`, id)
	change, err = set(id)
	check(err)
	if len(change.Added) != 0 || len(change.Removed) != 0 {
		t.Fatalf("retaining a grant changed its audience: %+v", change)
	}
	if _, err := set("missing"); !errors.Is(err, store.ErrConversationMemberDenied) {
		t.Fatalf("unknown target: %v", err)
	}
	old, err := st.GetGuestVisibility(ctx, channel.ID, guest.ID)
	if err != nil || !slices.Equal(old.ConversationIDs, []string{id}) {
		t.Fatalf("lost retained grant: %+v %v", old, err)
	}
	change, err = set()
	check(err)
	if len(change.Added) != 0 || !slices.Equal(change.Removed, []string{id}) {
		t.Fatalf("revoke delta: %+v", change)
	}
	if _, err := set(id); !errors.Is(err, store.ErrConversationMemberDenied) {
		t.Fatalf("reissued archived grant: %v", err)
	}
	if err := st.SetConversationPinned(ctx, id, user, guest.ID, true, now); !errors.Is(err, store.ErrConversationMemberDenied) {
		t.Fatalf("write after guest revocation: %v", err)
	}
}

func TestPGConversationAdmission(t *testing.T) {
	ctx := context.Background()
	st := openTestPGStore(t)
	now := int64(1795762800000)
	f := pgConversationFixture{st: st, now: now}
	convRows := func(tt *testing.T, convID string) (int, int) {
		tt.Helper()
		var convs, members int
		if err := st.Pool().QueryRow(ctx, `SELECT
			(SELECT COUNT(*) FROM conversations WHERE id = $1),
			(SELECT COUNT(*) FROM conversation_members WHERE conversation_id = $1)`, convID).Scan(&convs, &members); err != nil {
			tt.Fatalf("count conversation rows failed: %v", err)
		}
		return convs, members
	}
	memberRole := func(tt *testing.T, convID, memberKind, memberID string) (int, string) {
		tt.Helper()
		var count int
		var role string
		if err := st.Pool().QueryRow(ctx, `SELECT COUNT(*), COALESCE(MAX(role), '')
			FROM conversation_members WHERE conversation_id = $1 AND member_kind = $2 AND member_id = $3`,
			convID, memberKind, memberID).Scan(&count, &role); err != nil {
			tt.Fatalf("read conversation member failed: %v", err)
		}
		return count, role
	}
	insertGrant := func(tt *testing.T, channelID, subjectID, resourceID, createdBy string) {
		tt.Helper()
		if _, err := st.Pool().Exec(ctx, `INSERT INTO permission_grants (
			id, channel_id, subject_kind, subject_id, resource_kind, resource_id,
			actions_json, constraints_json, created_by, created_at
		) VALUES ($1, $2, 'user', $3, $4, $5, '["view","chat"]', '{}', $6, $7)`,
			protocol.NewID(protocol.IdPrefixPermissionGrant), channelID, subjectID,
			string(protocol.PermissionResourceKindConversation), resourceID, createdBy, now); err != nil {
			tt.Fatalf("insert permission_grant failed: %v", err)
		}
	}
	newConv := func(channelID, ownerID string, vis protocol.ConversationVisibility, seed bool) store.ConversationRecord {
		return store.ConversationRecord{
			SeedChannelMembers: seed,
			ID:                 protocol.NewID(protocol.IdPrefixConversation),
			ChannelID:          channelID,
			Kind:               protocol.ConversationKindGroup,
			Title:              "Admission Test",
			Visibility:         vis,
			CreatedBy:          ownerID,
			CreatedAt:          now,
			UpdatedAt:          now,
		}
	}
	userMember := func(userID, role string) store.ConversationMemberRecord {
		return store.ConversationMemberRecord{
			MemberKind: protocol.PrincipalKindUser,
			MemberID:   userID,
			Role:       role,
			JoinedAt:   now,
		}
	}

	t.Run("atomic rollback", func(t *testing.T) {
		owner := f.newUser(t, "admission_rollback_owner", protocol.UserStateActive)
		ch := f.newChannel(t, owner, "Admission Rollback")
		allowed := f.newUser(t, "admission_rollback_allowed", protocol.UserStateActive)
		f.joinChannel(t, ch.ID, allowed, protocol.BaseRoleMember)
		outside := f.newUser(t, "admission_rollback_outside", protocol.UserStateActive)

		conv := newConv(ch.ID, owner.ID, protocol.ConversationVisibilityPrivate, false)
		if _, err := st.CreateConversation(ctx, conv, []store.ConversationMemberRecord{
			userMember(owner.ID, "owner"),
			userMember(allowed.ID, "member"),
			userMember(outside.ID, "member"),
		}); !errors.Is(err, store.ErrConversationMemberDenied) {
			t.Fatalf("expected ErrConversationMemberDenied, got %v", err)
		}
		if convs, members := convRows(t, conv.ID); convs != 0 || members != 0 {
			t.Fatalf("expected rolled back conversation and members, got convs=%d members=%d", convs, members)
		}
	})

	t.Run("cross channel member", func(t *testing.T) {
		ownerA := f.newUser(t, "admission_ch_a_owner", protocol.UserStateActive)
		chA := f.newChannel(t, ownerA, "Admission Channel A")
		ownerB := f.newUser(t, "admission_ch_b_owner", protocol.UserStateActive)
		chB := f.newChannel(t, ownerB, "Admission Channel B")
		cross := f.newUser(t, "admission_ch_a_member", protocol.UserStateActive)
		f.joinChannel(t, chA.ID, cross, protocol.BaseRoleMember)

		convB := newConv(chB.ID, ownerB.ID, protocol.ConversationVisibilityPrivate, false)
		if _, err := st.CreateConversation(ctx, convB, []store.ConversationMemberRecord{
			userMember(ownerB.ID, "owner"),
			userMember(cross.ID, "member"),
		}); !errors.Is(err, store.ErrConversationMemberDenied) {
			t.Fatalf("expected cross-channel member denied, got %v", err)
		}
		if convs, members := convRows(t, convB.ID); convs != 0 || members != 0 {
			t.Fatalf("cross-channel rejection persisted rows: convs=%d members=%d", convs, members)
		}

		convA := newConv(chA.ID, ownerA.ID, protocol.ConversationVisibilityPrivate, false)
		if _, err := st.CreateConversation(ctx, convA, []store.ConversationMemberRecord{
			userMember(ownerA.ID, "owner"),
			userMember(cross.ID, "member"),
		}); err != nil {
			t.Fatalf("same-channel member should be admitted: %v", err)
		}
		if convs, members := convRows(t, convA.ID); convs != 1 || members != 2 {
			t.Fatalf("same-channel conversation rows: convs=%d members=%d", convs, members)
		}
	})

	t.Run("cross space", func(t *testing.T) {
		ownerA := f.newUser(t, "admission_space_a_owner", protocol.UserStateActive)
		chA := f.newChannel(t, ownerA, "Admission Space A")
		ownerB := f.newUser(t, "admission_space_b_owner", protocol.UserStateActive)
		chB := f.newChannel(t, ownerB, "Admission Space B")

		foreignSpace := protocol.NewID("spc_")
		if _, err := st.Pool().Exec(ctx, `INSERT INTO spaces (id, channel_id, name, owner_user_id, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6)`,
			foreignSpace, chB.ID, "Foreign Space", ownerB.ID, now, now); err != nil {
			t.Fatalf("seed foreign space failed: %v", err)
		}
		bad := newConv(chA.ID, ownerA.ID, protocol.ConversationVisibilityPrivate, false)
		bad.SpaceID = foreignSpace
		if _, err := st.CreateConversation(ctx, bad, []store.ConversationMemberRecord{
			userMember(ownerA.ID, "owner"),
		}); !errors.Is(err, store.ErrConversationMemberDenied) {
			t.Fatalf("expected cross-channel space denied, got %v", err)
		}
		if convs, members := convRows(t, bad.ID); convs != 0 || members != 0 {
			t.Fatalf("cross-space rejection persisted rows: convs=%d members=%d", convs, members)
		}

		ownSpace := protocol.NewID("spc_")
		if _, err := st.Pool().Exec(ctx, `INSERT INTO spaces (id, channel_id, name, owner_user_id, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6)`,
			ownSpace, chA.ID, "Own Space", ownerA.ID, now, now); err != nil {
			t.Fatalf("seed own space failed: %v", err)
		}
		ok := newConv(chA.ID, ownerA.ID, protocol.ConversationVisibilityPrivate, false)
		ok.SpaceID = ownSpace
		if _, err := st.CreateConversation(ctx, ok, []store.ConversationMemberRecord{
			userMember(ownerA.ID, "owner"),
		}); err != nil {
			t.Fatalf("same-channel space should be admitted: %v", err)
		}
		var gotSpace string
		if err := st.Pool().QueryRow(ctx, `SELECT space_id FROM conversations WHERE id = $1`, ok.ID).Scan(&gotSpace); err != nil || gotSpace != ownSpace {
			t.Fatalf("persisted space_id=%q want %q err=%v", gotSpace, ownSpace, err)
		}
	})

	t.Run("unauthorized guest", func(t *testing.T) {
		owner := f.newUser(t, "admission_guest_owner", protocol.UserStateActive)
		ch := f.newChannel(t, owner, "Admission Guest")
		guest := f.newUser(t, "admission_guest", protocol.UserStateActive)
		f.joinChannel(t, ch.ID, guest, protocol.BaseRoleGuest)

		conv := newConv(ch.ID, owner.ID, protocol.ConversationVisibilityPrivate, false)
		members := []store.ConversationMemberRecord{
			userMember(owner.ID, "owner"),
			userMember(guest.ID, "guest"),
		}
		if _, err := st.CreateConversation(ctx, conv, members); !errors.Is(err, store.ErrConversationMemberDenied) {
			t.Fatalf("expected unauthorized guest denied, got %v", err)
		}
		if convs, gotMembers := convRows(t, conv.ID); convs != 0 || gotMembers != 0 {
			t.Fatalf("unauthorized guest persisted rows: convs=%d members=%d", convs, gotMembers)
		}

		insertGrant(t, ch.ID, guest.ID, protocol.NewID(protocol.IdPrefixConversation), owner.ID)
		if _, err := st.CreateConversation(ctx, conv, members); !errors.Is(err, store.ErrConversationMemberDenied) {
			t.Fatalf("grant for another conversation must not admit guest, got %v", err)
		}

		insertGrant(t, ch.ID, guest.ID, conv.ID, owner.ID)
		if _, err := st.CreateConversation(ctx, conv, members); err != nil {
			t.Fatalf("granted guest should be admitted: %v", err)
		}
		if convs, gotMembers := convRows(t, conv.ID); convs != 1 || gotMembers != 2 {
			t.Fatalf("granted guest conversation rows: convs=%d members=%d", convs, gotMembers)
		}
		if count, role := memberRole(t, conv.ID, string(protocol.PrincipalKindUser), guest.ID); count != 1 || role != "guest" {
			t.Fatalf("guest membership count=%d role=%q", count, role)
		}
	})

	t.Run("suspended user", func(t *testing.T) {
		owner := f.newUser(t, "admission_suspended_owner", protocol.UserStateActive)
		ch := f.newChannel(t, owner, "Admission Suspended")
		suspended := f.newUser(t, "admission_suspended", protocol.UserStateSuspended)
		f.joinChannel(t, ch.ID, suspended, protocol.BaseRoleMember)

		conv := newConv(ch.ID, owner.ID, protocol.ConversationVisibilityPrivate, false)
		if _, err := st.CreateConversation(ctx, conv, []store.ConversationMemberRecord{
			userMember(owner.ID, "owner"),
			userMember(suspended.ID, "member"),
		}); !errors.Is(err, store.ErrConversationMemberDenied) {
			t.Fatalf("expected suspended user denied, got %v", err)
		}
		if convs, gotMembers := convRows(t, conv.ID); convs != 0 || gotMembers != 0 {
			t.Fatalf("suspended user persisted rows: convs=%d members=%d", convs, gotMembers)
		}
	})

	t.Run("duplicate identities", func(t *testing.T) {
		owner := f.newUser(t, "admission_dup_owner", protocol.UserStateActive)
		ch := f.newChannel(t, owner, "Admission Duplicate")
		member := f.newUser(t, "admission_dup_member", protocol.UserStateActive)
		f.joinChannel(t, ch.ID, member, protocol.BaseRoleMember)

		agentID := protocol.NewID(protocol.IdPrefixAgentProfile)
		if _, err := st.CreateAgentProfile(ctx, store.AgentProfileRecord{
			ID:             agentID,
			ChannelID:      ch.ID,
			OwnerUserID:    owner.ID,
			WorkerDeviceID: "dev_pg_admission",
			CoreAgentSlug:  "worker",
			Handle:         "admission_agent_" + strings.ReplaceAll(strings.TrimPrefix(agentID, protocol.IdPrefixAgentProfile), "-", ""),
			DisplayName:    "Admission Agent",
			CreatedAt:      now,
			UpdatedAt:      now,
		}); err != nil {
			t.Fatalf("CreateAgentProfile failed: %v", err)
		}

		conv := newConv(ch.ID, owner.ID, protocol.ConversationVisibilityPrivate, false)
		dto, err := st.CreateConversation(ctx, conv, []store.ConversationMemberRecord{
			userMember(owner.ID, "owner"),
			userMember(member.ID, "member"),
			userMember(member.ID, "member"),
			userMember(owner.ID, "member"),
			{MemberKind: protocol.PrincipalKindAgent, MemberID: agentID, Role: "agent", JoinedAt: now},
			{MemberKind: protocol.PrincipalKindAgent, MemberID: agentID, Role: "agent", JoinedAt: now},
		})
		if err != nil {
			t.Fatalf("duplicate identities should dedupe cleanly: %v", err)
		}
		if dto.ID != conv.ID || dto.ChannelID != ch.ID {
			t.Fatalf("unexpected conversation dto: %+v", dto)
		}
		if convs, gotMembers := convRows(t, conv.ID); convs != 1 || gotMembers != 3 {
			t.Fatalf("duplicate identities rows: convs=%d members=%d", convs, gotMembers)
		}
		if count, role := memberRole(t, conv.ID, string(protocol.PrincipalKindUser), owner.ID); count != 1 || role != "owner" {
			t.Fatalf("owner membership count=%d role=%q", count, role)
		}
		if count, role := memberRole(t, conv.ID, string(protocol.PrincipalKindUser), member.ID); count != 1 || role != "member" {
			t.Fatalf("member membership count=%d role=%q", count, role)
		}
		if count, role := memberRole(t, conv.ID, string(protocol.PrincipalKindAgent), agentID); count != 1 || role != "agent" {
			t.Fatalf("agent membership count=%d role=%q", count, role)
		}
	})

	t.Run("public seed keeps single owner", func(t *testing.T) {
		owner := f.newUser(t, "admission_seed_owner", protocol.UserStateActive)
		ch := f.newChannel(t, owner, "Admission Seed")
		admin := f.newUser(t, "admission_seed_admin", protocol.UserStateActive)
		f.joinChannel(t, ch.ID, admin, protocol.BaseRoleAdmin)
		member := f.newUser(t, "admission_seed_member", protocol.UserStateActive)
		f.joinChannel(t, ch.ID, member, protocol.BaseRoleMember)
		guest := f.newUser(t, "admission_seed_guest", protocol.UserStateActive)
		f.joinChannel(t, ch.ID, guest, protocol.BaseRoleGuest)
		suspended := f.newUser(t, "admission_seed_suspended", protocol.UserStateSuspended)
		f.joinChannel(t, ch.ID, suspended, protocol.BaseRoleMember)

		conv := newConv(ch.ID, owner.ID, protocol.ConversationVisibilityMembers, true)
		insertGrant(t, ch.ID, guest.ID, conv.ID, owner.ID)
		if _, err := st.CreateConversation(ctx, conv, []store.ConversationMemberRecord{
			userMember(owner.ID, "owner"),
			userMember(member.ID, "member"),
		}); err != nil {
			t.Fatalf("public conversation create failed: %v", err)
		}
		if convs, gotMembers := convRows(t, conv.ID); convs != 1 || gotMembers != 3 {
			t.Fatalf("public seed rows: convs=%d members=%d, want 3 active non-guests", convs, gotMembers)
		}
		if count, role := memberRole(t, conv.ID, string(protocol.PrincipalKindUser), owner.ID); count != 1 || role != "owner" {
			t.Fatalf("seeded owner membership count=%d role=%q", count, role)
		}
		for _, want := range []struct {
			id   string
			role string
		}{
			{admin.ID, "member"},
			{member.ID, "member"},
		} {
			if count, role := memberRole(t, conv.ID, string(protocol.PrincipalKindUser), want.id); count != 1 || role != want.role {
				t.Fatalf("seed member %s count=%d role=%q want role %q", want.id, count, role, want.role)
			}
		}
		for _, excluded := range []store.UserRecord{guest, suspended} {
			if count, _ := memberRole(t, conv.ID, string(protocol.PrincipalKindUser), excluded.ID); count != 0 {
				t.Fatalf("excluded channel member %s was seeded", excluded.ID)
			}
		}
	})
}
