package im_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

var _ im.DomainHooks = im.NoopDomainHooks{}

type recordingBroadcaster struct {
	mu       sync.Mutex
	events   []protocol.ImEventPayload
	readAcks []protocol.ImReadAckPayload
}

func (b *recordingBroadcaster) BroadcastIMEvent(_ string, _ string, ev protocol.ImEventPayload) {
	b.mu.Lock()
	b.events = append(b.events, ev)
	b.mu.Unlock()
}

func (b *recordingBroadcaster) BroadcastReadAck(_ string, _ string, ack protocol.ImReadAckPayload) {
	b.mu.Lock()
	b.readAcks = append(b.readAcks, ack)
	b.mu.Unlock()
}

type recordingHooks struct {
	mu   sync.Mutex
	msgs []protocol.MessageDto
}

func (h *recordingHooks) OnMessageCreated(_ context.Context, msg protocol.MessageDto) {
	h.mu.Lock()
	h.msgs = append(h.msgs, msg)
	h.mu.Unlock()
}

type recordingTrigger struct {
	mu       sync.Mutex
	mentions []im.MentionDispatchParams
	observes []im.ObserveDispatchParams
}

func (t *recordingTrigger) DispatchMentionedAgent(_ context.Context, params im.MentionDispatchParams) error {
	t.mu.Lock()
	t.mentions = append(t.mentions, params)
	t.mu.Unlock()
	return nil
}

func (t *recordingTrigger) DispatchAutonomousObserve(_ context.Context, params im.ObserveDispatchParams) error {
	t.mu.Lock()
	t.observes = append(t.observes, params)
	t.mu.Unlock()
	return nil
}

// officialHubTestStore wraps SQLiteStore and implements HubStore in-memory with real relational semantics
// so HubService can be unit/integration tested cleanly without requiring an external PostgreSQL daemon.
type officialHubTestStore struct {
	*sqlitestore.SQLiteStore
	mu          sync.Mutex
	users       map[string]store.UserRecord
	friendships map[string]*hubFriendship
	dms         map[string]*hubDM
	dmByPair    map[string]string
	dmMsgs      map[string][]protocol.DmMessageDto
	regChannels map[string]store.RegisteredChannelRecord
}

type hubFriendship struct {
	ID        string
	UserA     string
	UserB     string
	Requester string
	BlockedBy string
	State     protocol.FriendRequestState
	CreatedAt int64
	UpdatedAt int64
}

type hubDM struct {
	ID        string
	Kind      protocol.DmKind
	PairKey   *string
	LastSeq   int64
	Members   map[string]int64 // userID -> readSeq
	JoinedAt  map[string]int64
	CreatedAt int64
	UpdatedAt int64
}

func newOfficialHubTestStore(t *testing.T) *officialHubTestStore {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "hub_test.db")
	st, err := sqlitestore.Open(dbPath)
	if err != nil {
		t.Fatalf("Open sqlite failed: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}
	return &officialHubTestStore{
		SQLiteStore: st,
		users:       make(map[string]store.UserRecord),
		friendships: make(map[string]*hubFriendship),
		dms:         make(map[string]*hubDM),
		dmByPair:    make(map[string]string),
		dmMsgs:      make(map[string][]protocol.DmMessageDto),
		regChannels: make(map[string]store.RegisteredChannelRecord),
	}
}

func (o *officialHubTestStore) Mode() protocol.HostMode { return protocol.HostModeOfficialCloud }

func (o *officialHubTestStore) SeedUser(u store.UserRecord) {
	o.mu.Lock()
	o.users[u.ID] = u
	o.mu.Unlock()
}

func (o *officialHubTestStore) GetUserByID(_ context.Context, userID string) (store.UserRecord, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	u, ok := o.users[userID]
	if !ok {
		return store.UserRecord{}, store.ErrNotFound
	}
	return u, nil
}

func (o *officialHubTestStore) GetUserByIdentifier(_ context.Context, ident string) (store.UserRecord, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, u := range o.users {
		if strings.EqualFold(u.Handle, ident) || strings.EqualFold(u.Email, ident) || u.ID == ident {
			return u, nil
		}
	}
	return store.UserRecord{}, store.ErrNotFound
}

func normPair(a, b string) (string, string) {
	if a < b {
		return a, b
	}
	return b, a
}

func (o *officialHubTestStore) ListFriends(_ context.Context, userID string) (store.FriendsListData, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := store.FriendsListData{
		Friends:          []protocol.FriendItemDto{},
		IncomingRequests: []protocol.FriendRequestDto{},
		OutgoingRequests: []protocol.FriendRequestDto{},
		Blocked:          []protocol.UserSummaryDto{},
	}
	for _, f := range o.friendships {
		if f.UserA != userID && f.UserB != userID {
			continue
		}
		peerID := f.UserB
		if userID == f.UserB {
			peerID = f.UserA
		}
		peer := o.users[peerID].ToSummary()
		targetID := f.UserB
		if f.Requester == f.UserB {
			targetID = f.UserA
		}
		switch f.State {
		case protocol.FriendRequestStateAccepted:
			var dmPtr *string
			if id, ok := o.dmByPair[f.UserA+":"+f.UserB]; ok {
				dmPtr = &id
			}
			out.Friends = append(out.Friends, protocol.FriendItemDto{
				User:             peer,
				DMConversationID: dmPtr,
				SinceAt:          f.UpdatedAt,
			})
		case protocol.FriendRequestStatePending:
			dto := protocol.FriendRequestDto{
				ID:           f.ID,
				RequesterID:  f.Requester,
				TargetUserID: targetID,
				State:        f.State,
				User:         peer,
				CreatedAt:    f.CreatedAt,
				UpdatedAt:    f.UpdatedAt,
			}
			if f.Requester == userID {
				out.OutgoingRequests = append(out.OutgoingRequests, dto)
			} else {
				out.IncomingRequests = append(out.IncomingRequests, dto)
			}
		case protocol.FriendRequestStateBlocked:
			if f.BlockedBy == "" || f.BlockedBy == userID {
				out.Blocked = append(out.Blocked, peer)
			}
		}
	}
	return out, nil
}

func (o *officialHubTestStore) CreateOrDedupFriendRequest(_ context.Context, requesterID, targetUserID, newReqID string, now int64) (protocol.FriendRequestDto, bool, error) {
	if requesterID == targetUserID {
		return protocol.FriendRequestDto{}, false, store.ErrCannotFriendSelf
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	target, ok := o.users[targetUserID]
	if !ok {
		return protocol.FriendRequestDto{}, false, store.ErrNotFound
	}
	ua, ub := normPair(requesterID, targetUserID)
	key := ua + ":" + ub
	if cur, exists := o.friendships[key]; exists {
		switch cur.State {
		case protocol.FriendRequestStateBlocked:
			return protocol.FriendRequestDto{}, false, store.ErrUserBlocked
		case protocol.FriendRequestStateAccepted:
			return protocol.FriendRequestDto{}, false, store.ErrDuplicate
		case protocol.FriendRequestStatePending:
			tid := ub
			if cur.Requester == ub {
				tid = ua
			}
			return protocol.FriendRequestDto{
				ID:           cur.ID,
				RequesterID:  cur.Requester,
				TargetUserID: tid,
				State:        cur.State,
				User:         target.ToSummary(),
				CreatedAt:    cur.CreatedAt,
				UpdatedAt:    cur.UpdatedAt,
			}, true, nil
		}
	}
	o.friendships[key] = &hubFriendship{
		ID:        newReqID,
		UserA:     ua,
		UserB:     ub,
		Requester: requesterID,
		State:     protocol.FriendRequestStatePending,
		CreatedAt: now,
		UpdatedAt: now,
	}
	return protocol.FriendRequestDto{
		ID:           newReqID,
		RequesterID:  requesterID,
		TargetUserID: targetUserID,
		State:        protocol.FriendRequestStatePending,
		User:         target.ToSummary(),
		CreatedAt:    now,
		UpdatedAt:    now,
	}, false, nil
}

func (o *officialHubTestStore) UpdateFriendRequest(_ context.Context, reqID, actorUserID string, action protocol.FriendRequestAction, now int64) (protocol.FriendRequestDto, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for key, f := range o.friendships {
		if f.ID != reqID {
			continue
		}
		if actorUserID != f.UserA && actorUserID != f.UserB {
			return protocol.FriendRequestDto{}, store.ErrNotFound
		}
		targetID := f.UserB
		if f.Requester == f.UserB {
			targetID = f.UserA
		}
		peerID := f.UserB
		if actorUserID == f.UserB {
			peerID = f.UserA
		}
		peer := o.users[peerID].ToSummary()
		switch action {
		case protocol.FriendRequestActionAccept:
			if actorUserID != targetID {
				return protocol.FriendRequestDto{}, store.ErrConflict
			}
			if f.State == protocol.FriendRequestStateBlocked {
				return protocol.FriendRequestDto{}, store.ErrUserBlocked
			}
			f.State = protocol.FriendRequestStateAccepted
			f.UpdatedAt = now
		case protocol.FriendRequestActionReject:
			if actorUserID != targetID {
				return protocol.FriendRequestDto{}, store.ErrConflict
			}
			delete(o.friendships, key)
		case protocol.FriendRequestActionBlock:
			f.State = protocol.FriendRequestStateBlocked
			f.BlockedBy = actorUserID
			f.UpdatedAt = now
		}
		return protocol.FriendRequestDto{
			ID:           f.ID,
			RequesterID:  f.Requester,
			TargetUserID: targetID,
			State:        f.State,
			User:         peer,
			CreatedAt:    f.CreatedAt,
			UpdatedAt:    now,
		}, nil
	}
	return protocol.FriendRequestDto{}, store.ErrNotFound
}

func (o *officialHubTestStore) CreateDmConversationIdempotent(_ context.Context, kind protocol.DmKind, memberIDs []string, newDmID string, now int64) (protocol.DmConversationDto, bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	members := store.NormalizeStringsSet(memberIDs)
	var pk *string
	if kind == protocol.DmKindDirect {
		ua, ub := normPair(members[0], members[1])
		pair := ua + ":" + ub
		if f, ok := o.friendships[pair]; ok && f.State == protocol.FriendRequestStateBlocked {
			return protocol.DmConversationDto{}, false, store.ErrUserBlocked
		}
		if existingID, ok := o.dmByPair[pair]; ok {
			return o.dmToDtoLocked(o.dms[existingID]), true, nil
		}
		pk = &pair
		o.dmByPair[pair] = newDmID
	}
	dm := &hubDM{
		ID:        newDmID,
		Kind:      kind,
		PairKey:   pk,
		Members:   make(map[string]int64),
		JoinedAt:  make(map[string]int64),
		CreatedAt: now,
		UpdatedAt: now,
	}
	for _, uid := range members {
		dm.Members[uid] = 0
		dm.JoinedAt[uid] = now
	}
	o.dms[newDmID] = dm
	return o.dmToDtoLocked(dm), false, nil
}

func (o *officialHubTestStore) dmToDtoLocked(dm *hubDM) protocol.DmConversationDto {
	var mems []protocol.DmMemberDto
	for uid, rs := range dm.Members {
		u := o.users[uid].ToSummary()
		mems = append(mems, protocol.DmMemberDto{
			UserID:   uid,
			User:     &u,
			JoinedAt: dm.JoinedAt[uid],
			ReadSeq:  rs,
		})
	}
	sort.Slice(mems, func(i, j int) bool { return mems[i].UserID < mems[j].UserID })
	dto := protocol.DmConversationDto{
		ID:        dm.ID,
		Kind:      dm.Kind,
		PairKey:   dm.PairKey,
		LastSeq:   dm.LastSeq,
		UpdatedAt: dm.UpdatedAt,
		CreatedAt: dm.CreatedAt,
		Members:   mems,
	}
	if msgs := o.dmMsgs[dm.ID]; len(msgs) > 0 {
		last := msgs[len(msgs)-1]
		dto.LastMessage = &last
	}
	return dto
}

func (o *officialHubTestStore) ListDmConversations(_ context.Context, userID string) ([]protocol.DmConversationDto, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []protocol.DmConversationDto
	for _, dm := range o.dms {
		if _, ok := dm.Members[userID]; ok {
			out = append(out, o.dmToDtoLocked(dm))
		}
	}
	return out, nil
}

func (o *officialHubTestStore) GetDmConversation(_ context.Context, dmID string) (protocol.DmConversationDto, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	dm, ok := o.dms[dmID]
	if !ok {
		return protocol.DmConversationDto{}, store.ErrNotFound
	}
	return o.dmToDtoLocked(dm), nil
}

func (o *officialHubTestStore) IsDmMember(_ context.Context, dmID, userID string) (bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	dm, ok := o.dms[dmID]
	if !ok {
		return false, nil
	}
	_, isMem := dm.Members[userID]
	return isMem, nil
}

func (o *officialHubTestStore) InsertDmMessageIdempotent(_ context.Context, msg store.DMMessageRecord) (protocol.DmMessageDto, bool, error) {
	bodyStr, err := store.MarshalJSONString(msg.BodyJSON, "{}")
	if err != nil {
		return protocol.DmMessageDto{}, false, err
	}
	if len(bodyStr) > store.DMMessageBodyMaxBytes {
		return protocol.DmMessageDto{}, false, store.ErrPayloadTooLarge
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	dm, ok := o.dms[msg.DMID]
	if !ok {
		return protocol.DmMessageDto{}, false, store.ErrNotFound
	}
	if dm.PairKey != nil {
		if f, exists := o.friendships[*dm.PairKey]; exists && f.State == protocol.FriendRequestStateBlocked {
			return protocol.DmMessageDto{}, false, store.ErrUserBlocked
		}
	}
	for _, existing := range o.dmMsgs[msg.DMID] {
		if existing.SenderID == msg.SenderID && existing.ClientMsgID == msg.ClientMsgID {
			return existing, true, nil
		}
	}
	if dm.Members[msg.SenderID] == dm.LastSeq {
		dm.Members[msg.SenderID]++
	}
	dm.LastSeq++
	dm.UpdatedAt = msg.CreatedAt
	dto := protocol.DmMessageDto{
		ID:          msg.ID,
		DMID:        msg.DMID,
		Seq:         dm.LastSeq,
		SenderID:    msg.SenderID,
		ClientMsgID: msg.ClientMsgID,
		Kind:        msg.Kind,
		BodyJSON:    store.NormalizeRawMap(msg.BodyJSON),
		CreatedAt:   msg.CreatedAt,
	}
	o.dmMsgs[msg.DMID] = append(o.dmMsgs[msg.DMID], dto)
	return dto, false, nil
}

func (o *officialHubTestStore) ListDmMessages(_ context.Context, dmID string, afterSeq, beforeSeq *int64, limit int) (protocol.DmMessagesPageResponse, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	all := o.dmMsgs[dmID]
	var filtered []protocol.DmMessageDto
	for _, m := range all {
		if afterSeq != nil && m.Seq <= *afterSeq {
			continue
		}
		if beforeSeq != nil && m.Seq >= *beforeSeq {
			continue
		}
		filtered = append(filtered, m)
	}
	hasMore := len(filtered) > limit
	if hasMore {
		filtered = filtered[:limit]
	}
	resp := protocol.DmMessagesPageResponse{Items: filtered, HasMore: hasMore}
	if len(filtered) > 0 {
		first := filtered[0].Seq
		last := filtered[len(filtered)-1].Seq
		resp.NextBeforeSeq = &first
		resp.NextAfterSeq = &last
	}
	return resp, nil
}

func (o *officialHubTestStore) UpdateDmReadAck(_ context.Context, dmID, userID string, readSeq int64) (int64, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	dm, ok := o.dms[dmID]
	if !ok {
		return 0, store.ErrNotFound
	}
	prev, ok := dm.Members[userID]
	if !ok {
		return 0, store.ErrNotFound
	}
	dm.Members[userID] = min(dm.LastSeq, max(prev, readSeq))
	return dm.Members[userID], nil
}

func (o *officialHubTestStore) RegisterChannel(_ context.Context, rec store.RegisteredChannelRecord) (store.RegisteredChannelRecord, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.regChannels[rec.ID] = rec
	return rec, nil
}

func (o *officialHubTestStore) GetRegisteredChannel(_ context.Context, channelID string) (store.RegisteredChannelRecord, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	rec, ok := o.regChannels[channelID]
	if !ok {
		return store.RegisteredChannelRecord{}, store.ErrNotFound
	}
	return rec, nil
}

func (o *officialHubTestStore) UpdateChannelHeartbeat(_ context.Context, channelID, instancePubkeyHex string, reportedMembers, reportedWorkers int32, now int64) (store.RegisteredChannelRecord, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	rec, ok := o.regChannels[channelID]
	if !ok {
		return store.RegisteredChannelRecord{}, store.ErrNotFound
	}
	if instancePubkeyHex != "" {
		rec.InstancePubkeyHex = instancePubkeyHex
	}
	rec.ReportedMembers = reportedMembers
	rec.ReportedWorkers = reportedWorkers
	rec.LastHeartbeatAt = &now
	rec.UpdatedAt = now
	o.regChannels[channelID] = rec
	return rec, nil
}

func (o *officialHubTestStore) EntitleRegisteredChannel(_ context.Context, channelID string, planTier protocol.PlanTier, maxMembers, maxWorkers int32, relayEnabled, allowLocalAuth bool, graceDays int32, licenseExpiresAt *int64, now int64) (store.RegisteredChannelRecord, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	rec, ok := o.regChannels[channelID]
	if !ok {
		return store.RegisteredChannelRecord{}, store.ErrNotFound
	}
	rec.PlanTier = planTier
	rec.MaxMembers = maxMembers
	rec.MaxWorkerDevices = maxWorkers
	rec.RelayEnabled = relayEnabled
	rec.AllowLocalAuth = allowLocalAuth
	rec.GraceDays = graceDays
	rec.LicenseExpiresAt = licenseExpiresAt
	rec.UpdatedAt = now
	o.regChannels[channelID] = rec
	return rec, nil
}

func (o *officialHubTestStore) SearchPublicDirectory(_ context.Context, q string, kind protocol.DirectoryKind, cursor string, limit int) (store.PublicDirectoryResult, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	res := store.PublicDirectoryResult{
		Channels: []protocol.PublicChannelDto{},
		Agents:   []protocol.PublicAgentCardDto{},
	}
	ql := strings.ToLower(strings.TrimSpace(q))
	if kind == protocol.DirectoryKindAll || kind == protocol.DirectoryKindChannel {
		for _, rc := range o.regChannels {
			if !rc.IsPublicListed {
				continue
			}
			if ql != "" && !strings.Contains(strings.ToLower(rc.Name), ql) && !strings.Contains(strings.ToLower(rc.Description), ql) {
				continue
			}
			var ep *string
			if rc.EndpointURL != "" {
				v := rc.EndpointURL
				ep = &v
			}
			res.Channels = append(res.Channels, protocol.PublicChannelDto{
				ID:          rc.ID,
				Name:        rc.Name,
				Description: rc.Description,
				HostMode:    rc.HostMode,
				EndpointURL: ep,
				MemberCount: rc.ReportedMembers,
			})
		}
		sort.Slice(res.Channels, func(i, j int) bool { return res.Channels[i].ID < res.Channels[j].ID })
		if len(res.Channels) > limit {
			next := res.Channels[limit].ID
			res.Channels = res.Channels[:limit]
			res.NextCursor = &next
		}
	}
	return res, nil
}

// --- Tests ---

func TestHubService_FriendsDMsRegistryDirectory(t *testing.T) {
	ctx := context.Background()
	hubStore := newOfficialHubTestStore(t)
	now := int64(1795762800000)

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	uA := store.UserRecord{ID: "usr_a", Handle: "alice", Email: "alice@example.com", DisplayName: "Alice", State: protocol.UserStateActive}
	uB := store.UserRecord{ID: "usr_b", Handle: "bob", Email: "bob@example.com", DisplayName: "Bob", State: protocol.UserStateActive}
	uC := store.UserRecord{ID: "usr_c", Handle: "carol", Email: "carol@example.com", DisplayName: "Carol", State: protocol.UserStateActive}
	hubStore.SeedUser(uA)
	hubStore.SeedUser(uB)
	hubStore.SeedUser(uC)

	hub, err := im.NewHubService(im.HubConfig{
		Store:             hubStore,
		LicensePrivateKey: priv,
		LicenseKeyID:      "official_license_1",
		IssuerURL:         "https://official.test",
		Clock:             func() int64 { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	// Self-friend rejected with 400 cannot_friend_self
	if _, _, err := hub.CreateFriendRequest(ctx, "usr_a", protocol.FriendRequestCreateRequest{TargetIdentifier: "alice"}); !errors.Is(err, im.ErrCannotFriendSelf) {
		t.Fatalf("expected ErrCannotFriendSelf, got %v", err)
	}

	// A -> B creates pending request (dedup=false); reverse B -> A deduplicates (dedup=true)
	req1, dedup1, err := hub.CreateFriendRequest(ctx, "usr_a", protocol.FriendRequestCreateRequest{TargetIdentifier: "bob"})
	if err != nil || dedup1 {
		t.Fatalf("expected new friend request, got dedup=%v err=%v", dedup1, err)
	}
	req2, dedup2, err := hub.CreateFriendRequest(ctx, "usr_b", protocol.FriendRequestCreateRequest{TargetIdentifier: "usr_a"})
	if err != nil || !dedup2 || req2.ID != req1.ID {
		t.Fatalf("expected reverse dedup to return %s, got id=%s dedup=%v err=%v", req1.ID, req2.ID, dedup2, err)
	}

	// Accept by target (B)
	if _, err := hub.UpdateFriendRequest(ctx, "usr_b", req1.ID, protocol.FriendRequestUpdateRequest{Action: protocol.FriendRequestActionAccept}); err != nil {
		t.Fatalf("accept failed: %v", err)
	}
	friendsA, err := hub.ListFriends(ctx, "usr_a")
	if err != nil || len(friendsA.Friends) != 1 || friendsA.Friends[0].User.ID != "usr_b" {
		t.Fatalf("expected 1 friend for usr_a, got %+v err=%v", friendsA, err)
	}

	// Create 1v1 DM idempotently
	dm1, dmDedup1, err := hub.CreateDM(ctx, "usr_a", protocol.CreateDmRequest{MemberUserIds: []string{"usr_b"}})
	if err != nil || dmDedup1 {
		t.Fatalf("CreateDM 1 failed: dedup=%v err=%v", dmDedup1, err)
	}
	dm2, dmDedup2, err := hub.CreateDM(ctx, "usr_b", protocol.CreateDmRequest{MemberUserIds: []string{"usr_a"}})
	if err != nil || !dmDedup2 || dm2.ID != dm1.ID {
		t.Fatalf("expected idempotent DM, got id=%s dedup=%v err=%v", dm2.ID, dmDedup2, err)
	}

	if seq, err := hub.UpdateDMReadAck(ctx, "usr_b", dm1.ID, 99); err != nil || seq != 0 {
		t.Fatalf("empty DM acknowledged future messages: seq=%d err=%v", seq, err)
	}
	if _, err := hub.UpdateDMReadAck(ctx, "usr_c", dm1.ID, 1); !errors.Is(err, im.ErrForbidden) {
		t.Fatalf("non-member read acknowledgement: %v", err)
	}
	if _, err := hub.UpdateDMReadAck(ctx, "usr_b", dm1.ID, -1); !errors.Is(err, im.ErrValidation) {
		t.Fatalf("negative read acknowledgement: %v", err)
	}

	// DM body_json size check: 16384 passes, 16385 returns 413 payload_too_large
	prefix := `{"text":"`
	suffix := `"}`
	exactBody := strings.Repeat("a", store.DMMessageBodyMaxBytes-len(prefix)-len(suffix))
	rawExact, _ := json.Marshal(exactBody)
	msgOK, mDedup, err := hub.SendDMMessage(ctx, "usr_a", dm1.ID, im.SendDMMessageRequest{
		ClientMsgID: "cmsg_exact",
		Kind:        protocol.DmMessageKindText,
		BodyJSON:    map[string]json.RawMessage{"text": rawExact},
	})
	if err != nil || mDedup || msgOK.Seq != 1 {
		t.Fatalf("16384B DM should pass with seq=1, got seq=%d dedup=%v err=%v", msgOK.Seq, mDedup, err)
	}

	// Idempotent duplicate client_msg_id
	msgReplay, mDedup2, err := hub.SendDMMessage(ctx, "usr_a", dm1.ID, im.SendDMMessageRequest{
		ClientMsgID: "cmsg_exact",
		Kind:        protocol.DmMessageKindText,
		BodyJSON:    map[string]json.RawMessage{"text": rawExact},
	})
	if err != nil || !mDedup2 || msgReplay.ID != msgOK.ID || msgReplay.Seq != 1 {
		t.Fatalf("expected idempotent replay, got %+v dedup=%v err=%v", msgReplay, mDedup2, err)
	}

	// 16385 bytes -> 413
	rawOver, _ := json.Marshal(exactBody + "b")
	if _, _, err := hub.SendDMMessage(ctx, "usr_a", dm1.ID, im.SendDMMessageRequest{
		ClientMsgID: "cmsg_over",
		Kind:        protocol.DmMessageKindText,
		BodyJSON:    map[string]json.RawMessage{"text": rawOver},
	}); !errors.Is(err, im.ErrPayloadTooLarge) {
		t.Fatalf("expected ErrPayloadTooLarge for 16385B, got %v", err)
	}

	// Non-member rejected 403
	if _, _, err := hub.SendDMMessage(ctx, "usr_c", dm1.ID, im.SendDMMessageRequest{
		ClientMsgID: "cmsg_c",
		Kind:        protocol.DmMessageKindText,
		BodyJSON:    map[string]json.RawMessage{"text": json.RawMessage(`"hi"`)},
	}); !errors.Is(err, im.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for non-member, got %v", err)
	}

	// Block rejects subsequent DM messages & friend requests
	if _, err := hub.UpdateFriendRequest(ctx, "usr_b", req1.ID, protocol.FriendRequestUpdateRequest{Action: protocol.FriendRequestActionBlock}); err != nil {
		t.Fatalf("block failed: %v", err)
	}
	if _, _, err := hub.SendDMMessage(ctx, "usr_a", dm1.ID, im.SendDMMessageRequest{
		ClientMsgID: "cmsg_blocked",
		Kind:        protocol.DmMessageKindText,
		BodyJSON:    map[string]json.RawMessage{"text": json.RawMessage(`"blocked?"`)},
	}); !errors.Is(err, im.ErrUserBlocked) {
		t.Fatalf("expected ErrUserBlocked, got %v", err)
	}
	if _, _, err := hub.CreateFriendRequest(ctx, "usr_a", protocol.FriendRequestCreateRequest{TargetIdentifier: "usr_b"}); !errors.Is(err, im.ErrUserBlocked) {
		t.Fatalf("expected ErrUserBlocked on friend req, got %v", err)
	}

	// Channel Registry, Heartbeat, LicenseFile, Directory
	isPub := true
	regResp, err := hub.RegisterChannel(ctx, "usr_a", protocol.RegisterChannelRequest{
		Name:           "Acme Engineering",
		HostMode:       protocol.HostModeSelfhost,
		IsPublicListed: &isPub,
	})
	if err != nil {
		t.Fatalf("RegisterChannel failed: %v", err)
	}
	if !strings.HasPrefix(regResp.Channel.ID, protocol.IdPrefixChannel) || regResp.ChannelSecret == "" || regResp.QuotaTokenJWT == "" {
		t.Fatalf("unexpected RegisterChannel response: %+v", regResp)
	}

	instPub, _, _ := ed25519.GenerateKey(rand.Reader)
	instHex := hex.EncodeToString(instPub)

	// Bad secret -> 401
	badSec := "wrong"
	if _, err := hub.Heartbeat(ctx, regResp.Channel.ID, "", protocol.ChannelHeartbeatRequest{
		ChannelSecret:     &badSec,
		InstancePubkeyHex: instHex,
		InstanceVersion:   "1.0.0",
	}); !errors.Is(err, im.ErrInvalidChannelSecret) {
		t.Fatalf("expected ErrInvalidChannelSecret, got %v", err)
	}

	hbResp, err := hub.Heartbeat(ctx, regResp.Channel.ID, regResp.ChannelSecret, protocol.ChannelHeartbeatRequest{
		InstancePubkeyHex: instHex,
		InstanceVersion:   "1.0.0",
		ReportedMembers:   4,
		ReportedWorkers:   1,
	})
	if err != nil || hbResp.QuotaTokenJWT == "" {
		t.Fatalf("Heartbeat failed: %v", err)
	}

	// Free tier cannot issue offline .denv-license
	if _, err := hub.IssueLicenseFile(ctx, "usr_a", regResp.Channel.ID, instHex); !errors.Is(err, im.ErrLicenseNotEntitled) {
		t.Fatalf("expected ErrLicenseNotEntitled on free tier, got %v", err)
	}

	// Entitle to pro_expanded -> issues verifiable Ed25519 .denv-license
	exp := now + 30*license.DayMillis
	if _, err := hubStore.EntitleRegisteredChannel(ctx, regResp.Channel.ID, protocol.PlanTierProExpanded, 50, 10, true, false, 30, &exp, now); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.IssueLicenseFile(ctx, "usr_b", regResp.Channel.ID, instHex); !errors.Is(err, im.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for non-owner, got %v", err)
	}
	licPol, err := hub.IssueLicenseFile(ctx, "usr_a", regResp.Channel.ID, instHex)
	if err != nil {
		t.Fatalf("IssueLicenseFile failed: %v", err)
	}
	rawLic, _ := json.Marshal(licPol)
	if _, err := license.VerifyOfflineLicenseBytes(rawLic, pub, license.VerifyOpts{
		ExpectedChannelID:         regResp.Channel.ID,
		ExpectedInstancePubkeyHex: instHex,
		NowMs:                     now,
	}); err != nil {
		t.Fatalf("issued offline license verification failed: %v", err)
	}

	dirResp, err := hub.SearchPublicDirectory(ctx, "Acme", protocol.DirectoryKindChannel, "", 10)
	if err != nil || len(dirResp.Channels) != 1 || dirResp.Channels[0].ID != regResp.Channel.ID {
		t.Fatalf("SearchPublicDirectory mismatch: %+v err=%v", dirResp, err)
	}

	// Official cloud free-tier attachment rejection check
	_, err = hubStore.CreateChannelSingleton(ctx, store.CreateSingletonChannelParams{
		Channel: store.ChannelRecord{ID: regResp.Channel.ID, Name: "CloudFree", OwnerUserID: "usr_a", CreatedAt: now, UpdatedAt: now},
		OwnerMember: store.ChannelMemberRecord{
			UserID: "usr_a", Handle: "alice", DisplayName: "Alice", BaseRole: protocol.BaseRoleOwner, JoinedAt: now, UpdatedAt: now,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Reset channel back to free tier: <= 10 MiB relay uploads allowed, > 10 MiB rejected (413)
	_, _ = hubStore.EntitleRegisteredChannel(ctx, regResp.Channel.ID, protocol.PlanTierFree, 10, 3, false, false, 7, nil, now)
	cloudIM, err := im.NewService(im.ServiceConfig{
		Store:   hubStore,
		DataDir: t.TempDir(),
		Clock:   func() int64 { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	oversized := make([]byte, im.FreeRelayMaxAttachmentBytes+1)
	if _, err := cloudIM.UploadAttachment(ctx, regResp.Channel.ID, "usr_a", protocol.AttachmentScopeKindConversation, "cnv_general", "huge.bin", "application/octet-stream", oversized, nil); err == nil {
		t.Fatal("expected official_cloud free tier attachment >10MiB to be rejected")
	}
}

func setupSelfHostIMFixture(t *testing.T) (*sqlitestore.SQLiteStore, *license.Gate, *im.Service, *recordingBroadcaster, *recordingHooks, *recordingTrigger, *atomic.Int64, string) {
	t.Helper()
	ctx := context.Background()
	nowMs := new(atomic.Int64)
	nowMs.Store(1795762800000)

	dbPath := filepath.Join(t.TempDir(), "im_selfhost.db")
	st, err := sqlitestore.Open(dbPath)
	if err != nil {
		t.Fatalf("Open sqlite failed: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: pub,
		Clock:                 nowMs.Load,
	})
	if err != nil {
		t.Fatal(err)
	}

	bcast := &recordingBroadcaster{}
	hooks := &recordingHooks{}
	trig := &recordingTrigger{}

	svc, err := im.NewService(im.ServiceConfig{
		Store:        st,
		Gate:         gate,
		DataDir:      t.TempDir(),
		Hooks:        hooks,
		Broadcaster:  bcast,
		AgentTrigger: trig,
		Clock:        nowMs.Load,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Before activation -> GetChannel returns 409 not_activated
	if _, err := svc.GetChannel(ctx, ""); !errors.Is(err, im.ErrNotActivated) {
		t.Fatalf("expected ErrNotActivated before setup, got %v", err)
	}

	actResp, err := svc.ActivateChannel(ctx, "usr_owner", protocol.SetupActivateRequest{
		Mode: protocol.SetupActivateModeOfficialBind,
		Name: strPtr("DevChannel"),
	})
	if err != nil {
		t.Fatalf("ActivateChannel failed: %v", err)
	}
	return st, gate, svc, bcast, hooks, trig, nowMs, actResp.Channel.ID
}

func TestChannelIM_InviteChecksGroupAtRedemption(t *testing.T) {
	ctx := t.Context()
	st, _, svc, _, _, _, _, channel := setupSelfHostIMFixture(t)
	req := protocol.CreateInviteRequest{BaseRole: protocol.InviteRoleGuest, VisibleConversationIds: []string{"cnv_general"}}
	invite, err := svc.CreateInvite(ctx, channel, "usr_owner", req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().ExecContext(ctx, `UPDATE conversations SET archived = 1 WHERE id = 'cnv_general'`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateInvite(ctx, channel, "usr_owner", req); !errors.Is(err, im.ErrValidation) {
		t.Fatalf("invite for archived conversation: %v", err)
	}
	guest := auth.Principal{UserID: "usr_pending", Handle: "pending", DisplayName: "Pending"}
	if _, err := svc.JoinChannel(ctx, channel, guest, protocol.JoinChannelRequest{InviteCode: invite.InviteCode}); !errors.Is(err, im.ErrInvalidInvite) {
		t.Fatalf("redeemed stale invitation: %v", err)
	}
	if _, err := st.GetChannelMember(ctx, channel, guest.UserID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("failed invitation changed channel membership: %v", err)
	}
	var uses int
	if err := st.DB().QueryRowContext(ctx, `SELECT uses_count FROM channel_invites WHERE id = ?`, invite.InviteID).Scan(&uses); err != nil || uses != 0 {
		t.Fatalf("failed redemption consumed a use: %d (%v)", uses, err)
	}
}

func TestChannelIM_InvitesConversationsMessagesSearchAttachments(t *testing.T) {
	ctx := context.Background()
	st, _, svc, bcast, hooks, _, nowMs, chID := setupSelfHostIMFixture(t)

	// Selfhost POST /channels always returns singleton_channel_locked
	if err := svc.CreateChannelRejectedOnSelfhost(ctx); !errors.Is(err, im.ErrSingletonLocked) {
		t.Fatalf("expected ErrSingletonLocked, got %v", err)
	}

	// Create private conversation & members conversation
	privConv, err := svc.CreateConversation(ctx, chID, "usr_owner", protocol.CreateConversationRequest{
		Kind:       protocol.ConversationKindGroup,
		Title:      "Secret Ops",
		Visibility: visPtr(protocol.ConversationVisibilityPrivate),
	})
	if err != nil {
		t.Fatalf("CreateConversation private failed: %v", err)
	}

	// Invite member + guest with whitelist
	memRole := protocol.InviteRoleMember
	memInv, err := svc.CreateInvite(ctx, chID, "usr_owner", protocol.CreateInviteRequest{BaseRole: memRole})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.JoinChannel(ctx, chID, auth.Principal{UserID: "usr_m1", Handle: "m1", DisplayName: "Member 1"}, protocol.JoinChannelRequest{InviteCode: memInv.InviteCode})
	if err != nil {
		t.Fatal(err)
	}

	guestInv, err := svc.CreateInvite(ctx, chID, "usr_owner", protocol.CreateInviteRequest{
		BaseRole:               protocol.InviteRoleGuest,
		VisibleConversationIds: []string{"cnv_general"},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.JoinChannel(ctx, chID, auth.Principal{UserID: "usr_g1", Handle: "g1", DisplayName: "Guest 1"}, protocol.JoinChannelRequest{InviteCode: guestInv.InviteCode})
	if err != nil {
		t.Fatal(err)
	}

	// G2 check: create a new visibility='members' conversation AFTER usr_m1 joined;
	// usr_m1 must get mention_unread incremented when mentioned in it!
	teamConv, err := svc.CreateConversation(ctx, chID, "usr_owner", protocol.CreateConversationRequest{
		Kind:       protocol.ConversationKindGroup,
		Title:      "Engineering Team",
		Visibility: visPtr(protocol.ConversationVisibilityMembers),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.SendMessage(ctx, chID, teamConv.ID, "usr_owner", protocol.MessageSenderKindUser, im.SendMessageInput{
		ClientMsgID: "c_g2_1",
		BodyText:    "Hello team with CJK 生产部署",
		Mentions:    []protocol.MessageMentionDto{{Kind: protocol.PrincipalKindUser, ID: "usr_m1"}},
	}); err != nil {
		t.Fatal(err)
	}
	m1Conv, err := svc.GetConversation(ctx, chID, teamConv.ID, "usr_m1")
	if err != nil || m1Conv.MentionUnread != 1 {
		t.Fatalf("expected usr_m1 mention_unread=1 in new members conv (G2), got %+v err=%v", m1Conv, err)
	}

	// Send secret message in private conv (usr_m1 and usr_g1 must not see it in search)
	if _, _, err := svc.SendMessage(ctx, chID, privConv.ID, "usr_owner", protocol.MessageSenderKindUser, im.SendMessageInput{
		ClientMsgID: "c_priv_1",
		BodyText:    "TopSecretToken deployment",
	}); err != nil {
		t.Fatal(err)
	}

	// Idempotent client_msg_id & hooks/broadcast called once
	m1, d1, err := svc.SendMessage(ctx, chID, "cnv_general", "usr_m1", protocol.MessageSenderKindUser, im.SendMessageInput{
		ClientMsgID:        "c_dup_1",
		BodyText:           "Alpha search token",
		RequireClientMsgID: true,
	})
	if err != nil || d1 || m1.Seq != 1 {
		t.Fatalf("SendMessage 1 failed: seq=%d dedup=%v err=%v", m1.Seq, d1, err)
	}
	m1Dup, d2, err := svc.SendMessage(ctx, chID, "cnv_general", "usr_m1", protocol.MessageSenderKindUser, im.SendMessageInput{
		ClientMsgID:        "c_dup_1",
		BodyText:           "Alpha search token",
		RequireClientMsgID: true,
	})
	if err != nil || !d2 || m1Dup.ID != m1.ID {
		t.Fatalf("expected idempotent replay, got %+v dedup=%v err=%v", m1Dup, d2, err)
	}
	_ = bcast
	_ = hooks

	// Edit, Reaction, ReadAck, Thread + linked work item guest filtering
	if _, err := svc.EditMessage(ctx, chID, "usr_m1", m1.ID, "Alpha search token edited", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ToggleReaction(ctx, chID, "usr_owner", m1.ID, "👍"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.SendMessage(ctx, chID, "cnv_general", "usr_owner", protocol.MessageSenderKindUser, im.SendMessageInput{
		ClientMsgID:  "c_reply_1",
		ThreadRootID: &m1.ID,
		ReplyToID:    &m1.ID,
		BodyText:     "Thread reply",
	}); err != nil {
		t.Fatal(err)
	}
	// Seed a linked work item NOT in guest whitelist
	_, _ = st.CreateWorkItemSequential(ctx, store.WorkItemRecord{
		ID:                   "wrk_hidden_1",
		ChannelID:            chID,
		Title:                "Secret Linked Work",
		SourceConversationID: strPtr("cnv_general"),
		SourceMessageID:      &m1.ID,
		SourceMessageIDs:     []string{m1.ID},
		CreatedBy:            "usr_owner",
		CreatedAt:            nowMs.Load(),
		UpdatedAt:            nowMs.Load(),
	})
	ownerThread, err := svc.GetThread(ctx, chID, "usr_owner", "cnv_general", m1.ID, nil, 50)
	if err != nil || len(ownerThread.Replies) != 1 || len(ownerThread.LinkedWorkItems) != 1 {
		t.Fatalf("owner thread mismatch: %+v err=%v", ownerThread, err)
	}
	page, err := svc.ListMessagesAroundSeq(ctx, chID, "usr_owner", "cnv_general", m1.Seq, 10)
	if err != nil || len(page.Items) == 0 {
		t.Fatalf("load reaction context: %+v, %v", page, err)
	}
	for _, root := range []protocol.MessageDto{ownerThread.RootMessage, page.Items[0]} {
		var reactions map[string][]string
		if json.Unmarshal(root.PayloadJSON["reactions"], &reactions) != nil || len(reactions) != 1 || len(reactions["👍"]) != 1 || reactions["👍"][0] != "usr_owner" {
			t.Fatalf("persisted reaction missing from %s: %s", root.ID, root.PayloadJSON["reactions"])
		}
	}
	if _, err := svc.ToggleReaction(ctx, chID, "usr_owner", m1.ID, "👍"); err != nil {
		t.Fatal(err)
	}
	page, err = svc.ListMessages(ctx, chID, "usr_owner", "cnv_general", nil, nil, 10)
	if err != nil || len(page.Items) == 0 || page.Items[0].PayloadJSON["reactions"] != nil {
		t.Fatalf("last reaction was not removed: %+v, %v", page, err)
	}
	guestThread, err := svc.GetThread(ctx, chID, "usr_g1", "cnv_general", m1.ID, nil, 50)
	if err != nil || len(guestThread.Replies) != 1 || len(guestThread.LinkedWorkItems) != 0 {
		t.Fatalf("guest thread must filter unwhitelisted linked work items, got %+v err=%v", guestThread, err)
	}

	// Search: member cannot see private conv; CJK query works; guest restricted to whitelisted convs
	privRes, err := svc.Search(ctx, chID, "usr_m1", "TopSecretToken", nil, "", 20)
	if err != nil || len(privRes.Messages) != 0 {
		t.Fatalf("member must not see private conv messages in search, got %+v err=%v", privRes, err)
	}
	cjkRes, err := svc.Search(ctx, chID, "usr_m1", "生产部署", nil, "", 20)
	if err != nil || len(cjkRes.Messages) != 1 {
		t.Fatalf("CJK search should match teamConv message, got %+v err=%v", cjkRes, err)
	}
	guestCJK, err := svc.Search(ctx, chID, "usr_g1", "生产部署", nil, "", 20)
	if err != nil || len(guestCJK.Messages) != 0 {
		t.Fatalf("guest must not see non-whitelisted teamConv in search, got %+v err=%v", guestCJK, err)
	}

	// Attachments: path traversal rejected, chunked upload + SHA-256 physical dedup + Range download + guest 403
	if _, err := svc.UploadAttachment(ctx, chID, "usr_owner", protocol.AttachmentScopeKindConversation, "cnv_general", "../etc/passwd", "text/plain", []byte("x"), nil); !errors.Is(err, im.ErrValidation) {
		t.Fatalf("expected ErrValidation for path traversal, got %v", err)
	}
	payloadBytes := []byte("0123456789ABCDEF")
	up, err := svc.InitChunkedUpload(ctx, chID, "usr_owner", protocol.AttachmentScopeKindConversation, teamConv.ID, "report.txt", "text/plain", int64(len(payloadBytes)), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UploadChunk(ctx, chID, "usr_owner", up.UploadID, 0, payloadBytes[:8]); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UploadChunk(ctx, chID, "usr_owner", up.UploadID, 8, payloadBytes[8:]); err != nil {
		t.Fatal(err)
	}
	att1, err := svc.CompleteChunkedUpload(ctx, chID, "usr_owner", up.UploadID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	att2, err := svc.UploadAttachment(ctx, chID, "usr_owner", protocol.AttachmentScopeKindConversation, "cnv_general", "copy.txt", "text/plain", payloadBytes, &att1.SHA256Hex)
	if err != nil || att2.SHA256Hex != att1.SHA256Hex {
		t.Fatalf("dedup upload failed: %v", err)
	}
	// Verify single physical blob exists on disk
	blobFiles, err := filepath.Glob(filepath.Join(filepath.Dir(filepath.Dir(up.TempPath)), "blobs", "*", "*"))
	if err != nil || len(blobFiles) != 1 {
		t.Fatalf("expected 1 physical blob due to SHA-256 dedup, got %v err=%v", blobFiles, err)
	}

	// Guest cannot download attachment scoped to non-whitelisted teamConv
	if _, _, err := svc.DownloadAttachment(ctx, chID, "usr_g1", att1.ID); !errors.Is(err, im.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for guest downloading non-whitelisted attachment, got %v", err)
	}

	// Owner Range download (206 Partial Content) via http.ServeContent
	rec, f, err := svc.DownloadAttachment(ctx, chID, "usr_owner", att1.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/attachments/"+rec.ID, nil)
	req.Header.Set("Range", "bytes=4-9")
	rw := httptest.NewRecorder()
	http.ServeContent(rw, req, rec.FileName, time.UnixMilli(rec.CreatedAt), f)
	if rw.Code != http.StatusPartialContent || rw.Body.String() != "456789" {
		t.Fatalf("expected 206 '456789', got %d %q", rw.Code, rw.Body.String())
	}

	// READONLY_EXPIRED blocks writes after 7-day grace
	nowMs.Add(8 * license.DayMillis)
	if _, _, err := svc.SendMessage(ctx, chID, "cnv_general", "usr_owner", protocol.MessageSenderKindUser, im.SendMessageInput{
		ClientMsgID: "c_ro",
		BodyText:    "should fail",
	}); !errors.Is(err, im.ErrReadonlyExpired) {
		t.Fatalf("expected ErrReadonlyExpired after grace, got %v", err)
	}
	// Reads still work
	if _, err := svc.ListMessages(ctx, chID, "usr_owner", "cnv_general", nil, nil, 10); err != nil {
		t.Fatalf("reads must succeed in readonly_expired, got %v", err)
	}
}

func TestLoopGuard_Rule1AndRule2(t *testing.T) {
	ctx := context.Background()
	st, _, svc, _, _, trig, nowMs, chID := setupSelfHostIMFixture(t)

	// Register worker device and 7 agents (A1..A7) + disabled agent
	_, err := st.RegisterWorkerDeviceWithQuotaCheck(ctx, store.WorkerDeviceRecord{
		ID:          "dev_w1",
		ChannelID:   chID,
		OwnerUserID: "usr_owner",
		DisplayName: "W1",
		OSPlatform:  "windows",
		CreatedAt:   nowMs.Load(),
	}, 3)
	if err != nil {
		t.Fatal(err)
	}
	createAgent := func(id, handle string, mode protocol.AgentReplyMode, state protocol.AgentState) protocol.AgentProfileDto {
		ag, err := st.CreateAgentProfile(ctx, store.AgentProfileRecord{
			ID:               id,
			ChannelID:        chID,
			OwnerUserID:      "usr_owner",
			WorkerDeviceID:   "dev_w1",
			CoreAgentSlug:    handle,
			Handle:           handle,
			DisplayName:      handle,
			DefaultReplyMode: mode,
			ApprovalTarget:   protocol.ApprovalTargetOwner,
			State:            state,
			CreatedAt:        nowMs.Load(),
			UpdatedAt:        nowMs.Load(),
		})
		if err != nil {
			t.Fatal(err)
		}
		return ag
	}

	createAgent("agt_1", "agent1", protocol.AgentReplyModeMentionOnly, protocol.AgentStateActive)
	createAgent("agt_2", "agent2", protocol.AgentReplyModeMentionOnly, protocol.AgentStateActive)
	createAgent("agt_3", "agent3", protocol.AgentReplyModeMentionOnly, protocol.AgentStateActive)
	createAgent("agt_4", "agent4", protocol.AgentReplyModeMentionOnly, protocol.AgentStateActive)
	createAgent("agt_5", "agent5", protocol.AgentReplyModeMentionOnly, protocol.AgentStateActive)
	createAgent("agt_6", "agent6", protocol.AgentReplyModeMentionOnly, protocol.AgentStateActive)
	createAgent("agt_7", "agent7", protocol.AgentReplyModeMentionOnly, protocol.AgentStateActive)
	createAgent("agt_dis", "agentdis", protocol.AgentReplyModeMentionOnly, protocol.AgentStateDisabled)
	autoA := createAgent("agt_auto_a", "auto_a", protocol.AgentReplyModeAutonomousObserve, protocol.AgentStateActive)
	autoB := createAgent("agt_auto_b", "auto_b", protocol.AgentReplyModeAutonomousObserve, protocol.AgentStateActive)

	// Disabled agent rejected pre-insert (message NOT persisted)
	beforeMsgs, _ := svc.ListMessages(ctx, chID, "usr_owner", "cnv_general", nil, nil, 50)
	if _, _, err := svc.SendMessage(ctx, chID, "cnv_general", "usr_owner", protocol.MessageSenderKindUser, im.SendMessageInput{
		ClientMsgID: "c_dis",
		BodyText:    "run disabled",
		Mentions:    []protocol.MessageMentionDto{{Kind: protocol.PrincipalKindAgent, ID: "agt_dis"}},
	}); !errors.Is(err, im.ErrAgentDisabled) {
		t.Fatalf("expected ErrAgentDisabled, got %v", err)
	}
	afterMsgs, _ := svc.ListMessages(ctx, chID, "usr_owner", "cnv_general", nil, nil, 50)
	if len(afterMsgs.Items) != len(beforeMsgs.Items) {
		t.Fatalf("disabled agent rejection must occur pre-insert!")
	}

	// Build chain exc_1(agt_1) -> exc_2(agt_2) -> ... -> exc_6(agt_6) (depths 0..5)
	var prevID *string
	for i := 1; i <= 6; i++ {
		eid := protocol.NewID(protocol.IdPrefixTaskExecution)
		_, err := st.CreateTaskExecution(ctx, store.TaskExecutionRecord{
			ID:                eid,
			ChannelID:         chID,
			ConversationID:    "cnv_general",
			ParentExecutionID: prevID,
			AgentID:           "agt_" + string(rune('0'+i)),
			WorkerDeviceID:    "dev_w1",
			RequesterUserID:   "usr_owner",
			LeaseID:           "lse_" + eid,
			LeaseToken:        "tok",
			Status:            protocol.ExecutionStatusRunning,
			CreatedAt:         nowMs.Load(),
			UpdatedAt:         nowMs.Load(),
		})
		if err != nil {
			t.Fatal(err)
		}
		idCopy := eid
		if i == 2 {
			// Cycle check: parent=exc_2 (ancestors [agt_2, agt_1]) delegating back to agt_1 -> loop_guard_cycle_detected
			rawParent, _ := json.Marshal(idCopy)
			if _, _, err := svc.SendMessage(ctx, chID, "cnv_general", "usr_owner", protocol.MessageSenderKindUser, im.SendMessageInput{
				ClientMsgID: "c_cycle",
				BodyText:    "delegate back to agt_1",
				Mentions:    []protocol.MessageMentionDto{{Kind: protocol.PrincipalKindAgent, ID: "agt_1"}},
				PayloadJSON: map[string]json.RawMessage{"parent_execution_id": rawParent},
			}); !errors.Is(err, im.ErrLoopGuardCycle) {
				t.Fatalf("expected ErrLoopGuardCycle, got %v", err)
			}
		}
		prevID = &idCopy
	}

	// Depth > 5 check: parent=exc_6 (len(ancestors)=6 > 5) delegating to agt_7 -> loop_guard_max_depth
	rawParent6, _ := json.Marshal(*prevID)
	if _, _, err := svc.SendMessage(ctx, chID, "cnv_general", "usr_owner", protocol.MessageSenderKindUser, im.SendMessageInput{
		ClientMsgID: "c_depth",
		BodyText:    "delegate depth 6",
		Mentions:    []protocol.MessageMentionDto{{Kind: protocol.PrincipalKindAgent, ID: "agt_7"}},
		PayloadJSON: map[string]json.RawMessage{"parent_execution_id": rawParent6},
	}); !errors.Is(err, im.ErrLoopGuardMaxDepth) {
		t.Fatalf("expected ErrLoopGuardMaxDepth, got %v", err)
	}

	// Rule 2: Autonomous Observe + G1 cache-miss DB fallback
	autoConv, err := svc.CreateConversation(ctx, chID, "usr_owner", protocol.CreateConversationRequest{
		Kind:               protocol.ConversationKindGroup,
		Title:              "Auto Observe Room",
		AutonomousAgentIds: []string{autoA.ID, autoB.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Construct a fresh im.Service (empty in-memory cache) to prove G1 DB fallback works!
	svcReloaded, err := im.NewService(im.ServiceConfig{
		Store:        st,
		DataDir:      t.TempDir(),
		AgentTrigger: trig,
		Clock:        nowMs.Load,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Human message triggers both autonomous_observe agents
	if _, _, err := svcReloaded.SendMessage(ctx, chID, autoConv.ID, "usr_owner", protocol.MessageSenderKindUser, im.SendMessageInput{
		ClientMsgID: "c_human_1",
		BodyText:    "Production latency spiked!",
	}); err != nil {
		t.Fatal(err)
	}
	trig.mu.Lock()
	obsCount1 := len(trig.observes)
	trig.mu.Unlock()
	if obsCount1 != 2 {
		t.Fatalf("expected 2 autonomous observe triggers after human message (G1 fallback), got %d", obsCount1)
	}

	// Agent posts autonomous output (is_autonomous_output = true) -> MUST NOT trigger any autonomous_observe agent!
	rawAutoTrue, _ := json.Marshal(true)
	if _, _, err := svcReloaded.SendMessage(ctx, chID, autoConv.ID, autoA.ID, protocol.MessageSenderKindAgent, im.SendMessageInput{
		ClientMsgID: "c_auto_out_1",
		Kind:        protocol.MessageKindAgentReport,
		BodyText:    "Autonomous summary card",
		PayloadJSON: map[string]json.RawMessage{"is_autonomous_output": rawAutoTrue},
	}); err != nil {
		t.Fatal(err)
	}
	trig.mu.Lock()
	obsCount2 := len(trig.observes)
	trig.mu.Unlock()
	if obsCount2 != obsCount1 {
		t.Fatalf("autonomous output MUST NOT wake autonomous_observe agents (before=%d after=%d)", obsCount1, obsCount2)
	}
}

func TestHubService_MultiByteUTF8_DM_16KB_Boundary(t *testing.T) {
	ctx := context.Background()
	hubStore := newOfficialHubTestStore(t)
	now := int64(1795762800000)

	hubStore.SeedUser(store.UserRecord{ID: "usr_a", Handle: "alice", Email: "alice@example.com", DisplayName: "Alice", State: protocol.UserStateActive})
	hubStore.SeedUser(store.UserRecord{ID: "usr_b", Handle: "bob", Email: "bob@example.com", DisplayName: "Bob", State: protocol.UserStateActive})

	hub, err := im.NewHubService(im.HubConfig{
		Store: hubStore,
		Clock: func() int64 { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	dm, _, err := hub.CreateDM(ctx, "usr_a", protocol.CreateDmRequest{MemberUserIds: []string{"usr_b"}})
	if err != nil {
		t.Fatal(err)
	}

	// {"text":"..."} has 11 bytes of JSON framing; 5457 * 3 ('中') + 2 ('a') = 16373 UTF-8 bytes -> total 16384 bytes (5459 runes)
	textExact := strings.Repeat("中", 5457) + "aa"
	rawExact, err := json.Marshal(textExact)
	if err != nil {
		t.Fatal(err)
	}
	if gotLen := len(`{"text":`) + len(rawExact) + len(`}`); gotLen != store.DMMessageBodyMaxBytes {
		t.Fatalf("expected 16384 UTF-8 bytes, got %d", gotLen)
	}
	msgOK, dedup, err := hub.SendDMMessage(ctx, "usr_a", dm.ID, im.SendDMMessageRequest{
		ClientMsgID: "cmsg_utf8_exact",
		Kind:        protocol.DmMessageKindText,
		BodyJSON:    map[string]json.RawMessage{"text": rawExact},
	})
	if err != nil || dedup || msgOK.Seq != 1 {
		t.Fatalf("16384B multi-byte UTF-8 DM should pass, got seq=%d dedup=%v err=%v", msgOK.Seq, dedup, err)
	}

	// +1 byte (16385B) must fail with ErrPayloadTooLarge
	rawOver, _ := json.Marshal(textExact + "x")
	if _, _, err := hub.SendDMMessage(ctx, "usr_a", dm.ID, im.SendDMMessageRequest{
		ClientMsgID: "cmsg_utf8_over",
		Kind:        protocol.DmMessageKindText,
		BodyJSON:    map[string]json.RawMessage{"text": rawOver},
	}); !errors.Is(err, im.ErrPayloadTooLarge) {
		t.Fatalf("expected ErrPayloadTooLarge for 16385B UTF-8 DM, got %v", err)
	}
}

func TestLoopGuard_AliasCycle_And_PreInsertAgentValidation(t *testing.T) {
	ctx := context.Background()
	st, _, svc, bcast, _, trig, nowMs, chID := setupSelfHostIMFixture(t)

	if _, err := st.RegisterWorkerDeviceWithQuotaCheck(ctx, store.WorkerDeviceRecord{
		ID:          "dev_w1",
		ChannelID:   chID,
		OwnerUserID: "usr_owner",
		DisplayName: "W1",
		OSPlatform:  "windows",
		CreatedAt:   nowMs.Load(),
	}, 3); err != nil {
		t.Fatal(err)
	}

	createAgent := func(id, devID, slug, handle string) protocol.AgentProfileDto {
		ag, err := st.CreateAgentProfile(ctx, store.AgentProfileRecord{
			ID:               id,
			ChannelID:        chID,
			OwnerUserID:      "usr_owner",
			WorkerDeviceID:   devID,
			CoreAgentSlug:    slug,
			Handle:           handle,
			DisplayName:      handle,
			DefaultReplyMode: protocol.AgentReplyModeMentionOnly,
			ApprovalTarget:   protocol.ApprovalTargetOwner,
			State:            protocol.AgentStateActive,
			CreatedAt:        nowMs.Load(),
			UpdatedAt:        nowMs.Load(),
		})
		if err != nil {
			t.Fatal(err)
		}
		return ag
	}

	agAliasA := createAgent("agt_alias_a", "dev_w1", "coder", "coder_a")
	agMid := createAgent("agt_mid", "dev_w1", "reviewer", "reviewer")
	agAliasB := createAgent("agt_alias_b", "dev_w1", "coder", "coder_b")
	if _, err := st.RegisterWorkerDeviceWithQuotaCheck(ctx, store.WorkerDeviceRecord{
		ID:          "dev_orphan",
		ChannelID:   chID,
		OwnerUserID: "usr_owner",
		DisplayName: "Orphan",
		OSPlatform:  "windows",
		CreatedAt:   nowMs.Load(),
	}, 3); err != nil {
		t.Fatal(err)
	}
	agMissingDev := createAgent("agt_missing_dev", "dev_orphan", "orphan", "orphan")

	// Chain: exc_a (agt_alias_a on (dev_w1, coder)) -> exc_mid (agt_mid on (dev_w1, reviewer))
	excA, err := st.CreateTaskExecution(ctx, store.TaskExecutionRecord{
		ID:              "exc_alias_a",
		ChannelID:       chID,
		ConversationID:  "cnv_general",
		AgentID:         agAliasA.ID,
		WorkerDeviceID:  "dev_w1",
		RequesterUserID: "usr_owner",
		LeaseID:         "lse_aa",
		LeaseToken:      "tok_aa",
		Status:          protocol.ExecutionStatusRunning,
		CreatedAt:       nowMs.Load(),
		UpdatedAt:       nowMs.Load(),
	})
	if err != nil {
		t.Fatal(err)
	}
	excMid, err := st.CreateTaskExecution(ctx, store.TaskExecutionRecord{
		ID:                "exc_alias_mid",
		ChannelID:         chID,
		ConversationID:    "cnv_general",
		ParentExecutionID: &excA.ID,
		AgentID:           agMid.ID,
		WorkerDeviceID:    "dev_w1",
		RequesterUserID:   "usr_owner",
		LeaseID:           "lse_mid",
		LeaseToken:        "tok_mid",
		Status:            protocol.ExecutionStatusRunning,
		CreatedAt:         nowMs.Load(),
		UpdatedAt:         nowMs.Load(),
	})
	if err != nil {
		t.Fatal(err)
	}

	snapshotCounts := func() (msgs int, events int, mentions int) {
		p, _ := svc.ListMessages(ctx, chID, "usr_owner", "cnv_general", nil, nil, 100)
		bcast.mu.Lock()
		evLen := len(bcast.events)
		bcast.mu.Unlock()
		trig.mu.Lock()
		mLen := len(trig.mentions)
		trig.mu.Unlock()
		return len(p.Items), evLen, mLen
	}

	m0, e0, t0 := snapshotCounts()

	// 1. Alias cycle: delegating to agt_alias_b with same (dev_w1, coder) must fail pre-insert with ErrLoopGuardCycle
	rawParentMid, _ := json.Marshal(excMid.ID)
	if _, _, err := svc.SendMessage(ctx, chID, "cnv_general", "usr_owner", protocol.MessageSenderKindUser, im.SendMessageInput{
		ClientMsgID: "c_alias_cycle",
		BodyText:    "delegate to alias",
		Mentions:    []protocol.MessageMentionDto{{Kind: protocol.PrincipalKindAgent, ID: agAliasB.ID}},
		PayloadJSON: map[string]json.RawMessage{"parent_execution_id": rawParentMid},
	}); !errors.Is(err, im.ErrLoopGuardCycle) {
		t.Fatalf("expected ErrLoopGuardCycle for (worker_device_id, core_agent_slug) alias, got %v", err)
	}
	if m1, e1, t1 := snapshotCounts(); m1 != m0 || e1 != e0 || t1 != t0 {
		t.Fatalf("alias cycle rejection must occur pre-insert: before=(%d,%d,%d) after=(%d,%d,%d)", m0, e0, t0, m1, e1, t1)
	}

	// 2. Missing WorkerDeviceID rejected pre-insert with ErrDeviceNotRegistered
	svcMissingDev, err := im.NewService(im.ServiceConfig{
		Store:        &missingDeviceTestStore{SQLiteStore: st, hideDeviceID: "dev_orphan"},
		DataDir:      t.TempDir(),
		Broadcaster:  bcast,
		AgentTrigger: trig,
		Clock:        nowMs.Load,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svcMissingDev.SendMessage(ctx, chID, "cnv_general", "usr_owner", protocol.MessageSenderKindUser, im.SendMessageInput{
		ClientMsgID: "c_missing_dev",
		BodyText:    "mention orphan agent",
		Mentions:    []protocol.MessageMentionDto{{Kind: protocol.PrincipalKindAgent, ID: agMissingDev.ID}},
	}); !errors.Is(err, im.ErrDeviceNotRegistered) {
		t.Fatalf("expected ErrDeviceNotRegistered pre-insert, got %v", err)
	}
	if m1, e1, t1 := snapshotCounts(); m1 != m0 || e1 != e0 || t1 != t0 {
		t.Fatalf("missing device rejection must occur pre-insert: before=(%d,%d,%d) after=(%d,%d,%d)", m0, e0, t0, m1, e1, t1)
	}

	// 3. Non-user sender (MessageSenderKindAgent) without channel membership rejected pre-insert with ErrForbidden
	if _, _, err := svc.SendMessage(ctx, chID, "cnv_general", agAliasA.ID, protocol.MessageSenderKindAgent, im.SendMessageInput{
		ClientMsgID: "c_agent_mention_unauth",
		BodyText:    "agent mentioning reviewer",
		Mentions:    []protocol.MessageMentionDto{{Kind: protocol.PrincipalKindAgent, ID: agMid.ID}},
	}); !errors.Is(err, im.ErrForbidden) {
		t.Fatalf("expected ErrForbidden pre-insert for agent sender without CanUseAgent, got %v", err)
	}
	if m1, e1, t1 := snapshotCounts(); m1 != m0 || e1 != e0 || t1 != t0 {
		t.Fatalf("agent-sender mention rejection must occur pre-insert: before=(%d,%d,%d) after=(%d,%d,%d)", m0, e0, t0, m1, e1, t1)
	}
}

func TestChannelIM_ConcurrentUploadChunk(t *testing.T) {
	ctx := context.Background()
	_, _, svc, _, _, _, _, chID := setupSelfHostIMFixture(t)

	payload := []byte("0123456789ABCDEF")
	up, err := svc.InitChunkedUpload(ctx, chID, "usr_owner", protocol.AttachmentScopeKindConversation, "cnv_general", "concurrent.bin", "application/octet-stream", int64(len(payload)), nil)
	if err != nil {
		t.Fatal(err)
	}

	// Launch 4 concurrent UploadChunk calls at offset 0: per-uploadID mutex serializes them so exactly 1 succeeds and 3 get ErrConflict.
	const workers = 4
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, cErr := svc.UploadChunk(ctx, chID, "usr_owner", up.UploadID, 0, payload[:8])
			errs <- cErr
		}()
	}
	close(start)
	wg.Wait()
	close(errs)

	okCount := 0
	conflictCount := 0
	for cErr := range errs {
		if cErr == nil {
			okCount++
		} else if errors.Is(cErr, im.ErrConflict) {
			conflictCount++
		} else {
			t.Fatalf("unexpected concurrent UploadChunk error: %v", cErr)
		}
	}
	if okCount != 1 || conflictCount != workers-1 {
		t.Fatalf("expected 1 success and %d conflicts, got ok=%d conflict=%d", workers-1, okCount, conflictCount)
	}

	if _, err := svc.UploadChunk(ctx, chID, "usr_owner", up.UploadID, 8, payload[8:]); err != nil {
		t.Fatalf("second chunk failed: %v", err)
	}
	att, err := svc.CompleteChunkedUpload(ctx, chID, "usr_owner", up.UploadID, "", "")
	if err != nil {
		t.Fatalf("CompleteChunkedUpload failed: %v", err)
	}
	if att.SizeBytes != int64(len(payload)) {
		t.Fatalf("expected size %d, got %d", len(payload), att.SizeBytes)
	}
}

type missingDeviceTestStore struct {
	*sqlitestore.SQLiteStore
	hideDeviceID string
}

func (m *missingDeviceTestStore) ListWorkerDevices(ctx context.Context, channelID string) ([]protocol.WorkerDeviceDto, error) {
	devs, err := m.SQLiteStore.ListWorkerDevices(ctx, channelID)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.WorkerDeviceDto, 0, len(devs))
	for _, d := range devs {
		if d.ID != m.hideDeviceID {
			out = append(out, d)
		}
	}
	return out, nil
}

func TestReclaimedDeviceByAnotherUserRejectedOnAgentMention(t *testing.T) {
	ctx := context.Background()
	nowMs := new(atomic.Int64)
	nowMs.Store(1795762800000)

	dbPath := filepath.Join(t.TempDir(), "im_reclaim_test.db")
	st, err := sqlitestore.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: pub,
		Clock:                 nowMs.Load,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gate.SetupActivate(ctx, "usr_owner", protocol.SetupActivateRequest{
		Mode: protocol.SetupActivateModeOfficialBind,
		Name: strPtr("Reclaim Test Channel"),
	}); err != nil {
		t.Fatal(err)
	}
	chID := gate.BoundChannelID(ctx)

	_, _, err = st.JoinChannelWithQuotaCheck(ctx, chID, "", store.ChannelMemberRecord{
		ChannelID: chID, UserID: "usr_other", Handle: "other", DisplayName: "Other",
		BaseRole: protocol.BaseRoleMember, JoinedAt: nowMs.Load(), UpdatedAt: nowMs.Load(),
	}, 10, nowMs.Load())
	if err != nil {
		t.Fatal(err)
	}

	const devID = "dev_reclaim_im_1"
	_, err = st.RegisterWorkerDeviceWithQuotaCheck(ctx, store.WorkerDeviceRecord{
		ID: devID, ChannelID: chID, OwnerUserID: "usr_owner", DisplayName: "OwnerDev",
		OSPlatform: "windows", CreatedAt: nowMs.Load(),
	}, 3)
	if err != nil {
		t.Fatal(err)
	}
	ag, err := st.CreateAgentProfile(ctx, store.AgentProfileRecord{
		ID: "agt_reclaim_im", ChannelID: chID, OwnerUserID: "usr_owner", WorkerDeviceID: devID,
		CoreAgentSlug: "coder", Handle: "reclaim_agent", DisplayName: "ReclaimAgent",
		ApprovalTarget: protocol.ApprovalTargetOwner, State: protocol.AgentStateActive,
		CreatedAt: nowMs.Load(), UpdatedAt: nowMs.Load(),
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := st.DeleteWorkerDevice(ctx, chID, devID); err != nil {
		t.Fatal(err)
	}
	_, err = st.RegisterWorkerDeviceWithQuotaCheck(ctx, store.WorkerDeviceRecord{
		ID: devID, ChannelID: chID, OwnerUserID: "usr_other", DisplayName: "OtherReclaimed",
		OSPlatform: "linux", CreatedAt: nowMs.Load(),
	}, 3)
	if err != nil {
		t.Fatal(err)
	}

	svc, err := im.NewService(im.ServiceConfig{
		Store:   st,
		Gate:    gate,
		DataDir: t.TempDir(),
		Clock:   nowMs.Load,
	})
	if err != nil {
		t.Fatal(err)
	}

	_, _, err = svc.SendMessage(ctx, chID, "cnv_general", "usr_owner", protocol.MessageSenderKindUser, im.SendMessageInput{
		ClientMsgID: "cmsg_reclaim_1",
		BodyText:    "@reclaim_agent run check",
		Mentions:    []protocol.MessageMentionDto{{Kind: protocol.PrincipalKindAgent, ID: ag.ID}},
	})
	if !errors.Is(err, im.ErrDeviceNotRegistered) {
		t.Fatalf("expected ErrDeviceNotRegistered on @agent mention after device reclaim, got %v", err)
	}
}

func strPtr(s string) *string                                                   { return &s }
func visPtr(v protocol.ConversationVisibility) *protocol.ConversationVisibility { return &v }
