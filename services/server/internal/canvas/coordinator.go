package canvas

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
)

type boardState struct {
	mu       sync.Mutex
	loaded   bool
	board    BoardRecord
	objects  map[string]*BoardObject
	comments map[string]CommentPin
}

// Coordinator is the authoritative per-board_id multiplayer spatial canvas engine.
// It provides exact LWW parity with SpatialBoardCoordinator.cs (property-level LWW
// `(lamport, writer_id)`, strict `parent_id` DAG cycle rejection, base-62 fractional
// `sort_key`, monotonic `seq`, and `ForbiddenBoardPropKeys`), plus multi-user/AI
// PresenceHub integration, AI polite proposal-layer guards, and Office personal-board
// publish / bidirectional sync.
type Coordinator struct {
	store       *Store
	presenceHub *PresenceHub
	nowFn       func() time.Time

	boardsMu sync.Mutex
	boards   map[string]*boardState
}

// NewCoordinator creates a spatial canvas Coordinator backed by store and presenceHub.
func NewCoordinator(store *Store, presenceHub *PresenceHub, nowFn func() time.Time) *Coordinator {
	if presenceHub == nil {
		presenceHub = NewPresenceHub(nowFn)
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Coordinator{
		store:       store,
		presenceHub: presenceHub,
		nowFn:       nowFn,
		boards:      make(map[string]*boardState),
	}
}

// Store returns the underlying Store.
func (c *Coordinator) Store() *Store { return c.store }

// Presence returns the associated PresenceHub.
func (c *Coordinator) Presence() *PresenceHub { return c.presenceHub }

func (c *Coordinator) getOrCreateState(boardID string) *boardState {
	c.boardsMu.Lock()
	defer c.boardsMu.Unlock()
	st, ok := c.boards[boardID]
	if !ok {
		st = &boardState{
			objects:  make(map[string]*BoardObject),
			comments: make(map[string]CommentPin),
		}
		c.boards[boardID] = st
	}
	return st
}

func (c *Coordinator) ensureLoadedLocked(ctx context.Context, boardID string, st *boardState) error {
	if st.loaded {
		return nil
	}
	board, objects, comments, err := c.store.LoadBoardState(ctx, boardID)
	if err != nil {
		return err
	}
	st.board = board
	st.objects = objects
	st.comments = comments
	st.loaded = true
	return nil
}

// CreateBoard creates a new first-class spatial canvas document keyed by board_id.
func (c *Coordinator) CreateBoard(ctx context.Context, req CreateBoardRequest) (BoardRecord, error) {
	spaceID := strings.TrimSpace(req.SpaceID)
	if spaceID == "" {
		return BoardRecord{}, fmt.Errorf("%w: space_id is required", ErrInvalidInput)
	}
	boardID := strings.TrimSpace(req.BoardID)
	if boardID == "" {
		boardID = newCanvasID("brd_")
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = "Untitled Board"
	}

	st := c.getOrCreateState(boardID)
	st.mu.Lock()
	defer st.mu.Unlock()

	if st.loaded {
		return BoardRecord{}, ErrBoardAlreadyExist
	}
	if _, err := c.store.GetBoard(ctx, boardID); err == nil {
		return BoardRecord{}, ErrBoardAlreadyExist
	} else if !errors.Is(err, ErrBoardNotFound) {
		return BoardRecord{}, err
	}

	nowMs := c.nowFn().UnixMilli()
	rec := BoardRecord{
		BoardID:             boardID,
		OwnerKind:           NormalizeOwnerKind(req.OwnerKind, req.ProjectID, req.ChannelID),
		SpaceID:             spaceID,
		ProjectID:           strings.TrimSpace(req.ProjectID),
		ChannelID:           strings.TrimSpace(req.ChannelID),
		Title:               title,
		OwnerUserID:         strings.TrimSpace(req.OwnerUserID),
		SourceNodeID:        strings.TrimSpace(req.SourceNodeID),
		SourceOfficeBoardID: strings.TrimSpace(req.SourceOfficeBoardID),
		SyncMode:            NormalizeSyncMode(req.SyncMode),
		Seq:                 0,
		Archived:            false,
		CreatedAtUnixMs:     nowMs,
		UpdatedAtUnixMs:     nowMs,
	}
	if err := c.store.UpsertBoard(ctx, rec); err != nil {
		return BoardRecord{}, err
	}
	st.board = rec
	st.objects = make(map[string]*BoardObject)
	st.comments = make(map[string]CommentPin)
	st.loaded = true
	return rec, nil
}

// ListBoards returns boards owned by spaceID and/or projectID.
func (c *Coordinator) ListBoards(ctx context.Context, spaceID, projectID string, includeArchived bool) ([]BoardRecord, error) {
	return c.store.ListBoards(ctx, spaceID, projectID, includeArchived)
}

// GetSnapshot returns the authoritative snapshot of boardID including objects, comments, and live collaborators.
func (c *Coordinator) GetSnapshot(ctx context.Context, boardID string, includeDeleted bool) (BoardSnapshot, error) {
	boardID = strings.TrimSpace(boardID)
	if boardID == "" {
		return BoardSnapshot{}, ErrBoardNotFound
	}
	st := c.getOrCreateState(boardID)

	st.mu.Lock()
	if err := c.ensureLoadedLocked(ctx, boardID, st); err != nil {
		st.mu.Unlock()
		return BoardSnapshot{}, err
	}

	board := st.board
	objSlice := make([]*BoardObject, 0, len(st.objects))
	for _, obj := range st.objects {
		if includeDeleted || !obj.Deleted {
			objSlice = append(objSlice, obj)
		}
	}
	sort.Slice(objSlice, func(i, j int) bool {
		if objSlice[i].SortKey != objSlice[j].SortKey {
			return objSlice[i].SortKey < objSlice[j].SortKey
		}
		return objSlice[i].ID < objSlice[j].ID
	})
	objects := make(map[string]BoardObject, len(objSlice))
	for _, obj := range objSlice {
		objects[obj.ID] = cloneBoardObject(obj)
	}

	comments := make([]CommentPin, 0, len(st.comments))
	for _, pin := range st.comments {
		comments = append(comments, cloneCommentPin(pin))
	}
	sort.Slice(comments, func(i, j int) bool {
		if comments[i].CreatedAtUnixMs != comments[j].CreatedAtUnixMs {
			return comments[i].CreatedAtUnixMs < comments[j].CreatedAtUnixMs
		}
		return comments[i].PinID < comments[j].PinID
	})
	st.mu.Unlock()

	collaborators := c.presenceHub.GetCollaborators(boardID)

	return BoardSnapshot{
		BoardID:             board.BoardID,
		OwnerKind:           board.OwnerKind,
		SpaceID:             board.SpaceID,
		ProjectID:           board.ProjectID,
		ChannelID:           board.ChannelID,
		Title:               board.Title,
		SyncMode:            board.SyncMode,
		SourceNodeID:        board.SourceNodeID,
		SourceOfficeBoardID: board.SourceOfficeBoardID,
		Seq:                 board.Seq,
		Objects:             objects,
		Comments:            comments,
		Collaborators:       collaborators,
		CreatedAtUnixMs:     board.CreatedAtUnixMs,
		UpdatedAtUnixMs:     board.UpdatedAtUnixMs,
	}, nil
}

// ApplyOps applies a batch of property-level LWW operations to boardID with full parity to
// SpatialBoardCoordinator.cs plus the AI polite proposal-layer & human drag-lock guard.
func (c *Coordinator) ApplyOps(ctx context.Context, boardID string, req OpsRequest, senderConnectionID string) (OpsResponse, error) {
	boardID = strings.TrimSpace(boardID)
	if boardID == "" {
		return OpsResponse{}, ErrBoardNotFound
	}
	st := c.getOrCreateState(boardID)
	writerID := strings.TrimSpace(req.ClientID)
	if writerID == "" {
		writerID = "anonymous"
	}
	actorKind := NormalizeActorKind(req.ActorKind)

	st.mu.Lock()
	if err := c.ensureLoadedLocked(ctx, boardID, st); err != nil {
		st.mu.Unlock()
		return OpsResponse{}, err
	}

	if len(req.Ops) == 0 {
		seq := st.board.Seq
		st.mu.Unlock()
		return OpsResponse{
			BoardID:       boardID,
			Seq:           seq,
			AcceptedOpIDs: []string{},
			RejectedOps:   []RejectedOp{},
			Objects:       map[string]BoardObject{},
		}, nil
	}

	// Pre-validate ForbiddenBoardPropKeys atomically across the entire batch.
	if err := ValidateBoardObjectProps(req.Ops, st.objects, writerID); err != nil {
		st.mu.Unlock()
		return OpsResponse{}, err
	}

	nowMs := c.nowFn().UnixMilli()
	acceptedIDs := make([]string, 0, len(req.Ops))
	acceptedOps := make([]PropertyOp, 0, len(req.Ops))
	rejectedOps := make([]RejectedOp, 0)
	dirtyIDs := make(map[string]struct{})

	for idx, rawOp := range req.Ops {
		op := rawOp
		clientOpID := strings.TrimSpace(op.ClientOpID)
		if clientOpID == "" {
			clientOpID = fmt.Sprintf("op-%d", idx)
		}
		objectID := strings.TrimSpace(op.ObjectID)
		if objectID == "" || len(objectID) > 128 {
			rejectedOps = append(rejectedOps, RejectedOp{
				ClientOpID: clientOpID,
				ObjectID:   objectID,
				Code:       CodeInvalidObjectID,
				Message:    "object_id must be a non-empty string up to 128 characters.",
			})
			continue
		}

		var normalizedKind *string
		if op.Kind != nil && strings.TrimSpace(*op.Kind) != "" {
			k := strings.ToLower(strings.TrimSpace(*op.Kind))
			if !IsAllowedObjectKind(k) {
				rejectedOps = append(rejectedOps, RejectedOp{
					ClientOpID: clientOpID,
					ObjectID:   objectID,
					Code:       CodeInvalidObjectKind,
					Message:    fmt.Sprintf("Unsupported spatial object kind '%s'.", *op.Kind),
				})
				continue
			}
			normalizedKind = &k
		}

		mutatesParent := op.HasParentID || op.ParentID != nil || hasTimestampKey(op.Timestamps, "parent_id", "parentId")
		var candidateParentID *string
		if op.ParentID != nil && strings.TrimSpace(*op.ParentID) != "" {
			p := strings.TrimSpace(*op.ParentID)
			candidateParentID = &p
		}

		// --- AI Polite Proposal-Layer & Human Drag-Lock Guard ---
		effectiveActor := actorKind
		if strings.TrimSpace(op.ActorRole) != "" && strings.TrimSpace(req.ActorKind) == "" {
			effectiveActor = NormalizeActorKind(op.ActorRole)
		}
		forceProposal := op.ProposalOnly != nil && *op.ProposalOnly
		if effectiveActor == ActorAI || forceProposal {
			if lock, locked := c.presenceHub.ActiveHumanLock(boardID, objectID); locked {
				rejectedOps = append(rejectedOps, RejectedOp{
					ClientOpID: clientOpID,
					ObjectID:   objectID,
					Code:       CodeHumanDragConflict,
					Message:    fmt.Sprintf("Object '%s' is currently locked/dragged by human collaborator '%s' (%s); AI writes must not interrupt active human manipulation.", objectID, lock.DisplayName, lock.ClientID),
				})
				continue
			}

			policy := req.AIWritePolicy
			existingObj := st.objects[objectID]
			if existingObj != nil {
				if !canAIMutateExistingObject(existingObj, candidateParentID, policy, st.objects) {
					rejectedOps = append(rejectedOps, RejectedOp{
						ClientOpID: clientOpID,
						ObjectID:   objectID,
						Code:       CodeAIProposalRequired,
						Message:    fmt.Sprintf("AI cannot directly overwrite existing human object '%s' outside an authorized target section; create a proposal sticky/comment or target an authorized section instead.", objectID),
					})
					continue
				}
			} else {
				// New AI object defaults to the proposal layer unless explicitly placed in an authorized target section or AllowDirectMutation is true.
				inAllowedSection := isCandidateInAuthorizedSection(candidateParentID, policy, st.objects)
				directAllowed := !forceProposal && policy != nil && policy.AllowDirectMutation
				if forceProposal || (!directAllowed && !inAllowedSection) {
					op = tagOpAsProposal(op, writerID)
					if policy != nil && strings.TrimSpace(policy.ProposalSectionID) != "" && !mutatesParent && candidateParentID == nil {
						propSec := strings.TrimSpace(policy.ProposalSectionID)
						if _, exists := st.objects[propSec]; exists && !WouldCreateParentCycle(objectID, &propSec, st.objects) {
							candidateParentID = &propSec
							mutatesParent = true
							op.ParentID = &propSec
							op.HasParentID = true
						}
					}
				}
			}
		}

		// Pre-check DAG cycle before creating/mutating object.
		if mutatesParent && WouldCreateParentCycle(objectID, candidateParentID, st.objects) {
			parentStr := ""
			if candidateParentID != nil {
				parentStr = *candidateParentID
			}
			rejectedOps = append(rejectedOps, RejectedOp{
				ClientOpID: clientOpID,
				ObjectID:   objectID,
				Code:       CodeParentCycleDetected,
				Message:    fmt.Sprintf("Setting parent_id '%s' on object '%s' would create a cycle.", parentStr, objectID),
			})
			continue
		}

		obj, exists := st.objects[objectID]
		if !exists {
			initialKind := KindSticky
			if normalizedKind != nil {
				initialKind = *normalizedKind
			}
			defaultW, defaultH := DefaultDimensionsForKind(initialKind)
			obj = &BoardObject{
				ID:              objectID,
				Kind:            initialKind,
				Width:           defaultW,
				Height:          defaultH,
				Props:           make(map[string]json.RawMessage),
				PropTimestamps:  make(map[string]LwwTimestamp),
				UpdatedAtUnixMs: nowMs,
			}
			st.objects[objectID] = obj
		}

		fallbackTs := buildFallbackTimestamp(obj, op, writerID)

		if normalizedKind != nil {
			incomingTs := resolveFieldTimestamp(op.Timestamps, "kind", "", writerID, fallbackTs)
			if ShouldWinLww(incomingTs, getExistingFieldTimestamp(obj, "kind", "")) {
				obj.Kind = *normalizedKind
				obj.PropTimestamps["kind"] = incomingTs
			}
		}

		if mutatesParent {
			incomingTs := resolveFieldTimestamp(op.Timestamps, "parent_id", "parentId", writerID, fallbackTs)
			if ShouldWinLww(incomingTs, getExistingFieldTimestamp(obj, "parent_id", "parentId")) {
				if WouldCreateParentCycle(objectID, candidateParentID, st.objects) {
					parentStr := ""
					if candidateParentID != nil {
						parentStr = *candidateParentID
					}
					rejectedOps = append(rejectedOps, RejectedOp{
						ClientOpID: clientOpID,
						ObjectID:   objectID,
						Code:       CodeParentCycleDetected,
						Message:    fmt.Sprintf("Setting parent_id '%s' on object '%s' would create a cycle.", parentStr, objectID),
					})
					continue
				}
				if candidateParentID == nil {
					obj.ParentID = nil
				} else {
					p := *candidateParentID
					obj.ParentID = &p
				}
				delete(obj.PropTimestamps, "parentId")
				obj.PropTimestamps["parent_id"] = incomingTs
			}
		}

		if op.SortKey != nil && strings.TrimSpace(*op.SortKey) != "" {
			incomingTs := resolveFieldTimestamp(op.Timestamps, "sort_key", "sortKey", writerID, fallbackTs)
			if ShouldWinLww(incomingTs, getExistingFieldTimestamp(obj, "sort_key", "sortKey")) {
				obj.SortKey = strings.TrimSpace(*op.SortKey)
				delete(obj.PropTimestamps, "sortKey")
				obj.PropTimestamps["sort_key"] = incomingTs
			}
		}

		if op.X != nil && isFinite(*op.X) {
			incomingTs := resolveFieldTimestamp(op.Timestamps, "x", "", writerID, fallbackTs)
			if ShouldWinLww(incomingTs, getExistingFieldTimestamp(obj, "x", "")) {
				obj.X = *op.X
				obj.PropTimestamps["x"] = incomingTs
			}
		}

		if op.Y != nil && isFinite(*op.Y) {
			incomingTs := resolveFieldTimestamp(op.Timestamps, "y", "", writerID, fallbackTs)
			if ShouldWinLww(incomingTs, getExistingFieldTimestamp(obj, "y", "")) {
				obj.Y = *op.Y
				obj.PropTimestamps["y"] = incomingTs
			}
		}

		if op.Width != nil && isFinite(*op.Width) {
			incomingTs := resolveFieldTimestamp(op.Timestamps, "width", "", writerID, fallbackTs)
			if ShouldWinLww(incomingTs, getExistingFieldTimestamp(obj, "width", "")) {
				obj.Width = math.Max(1.0, *op.Width)
				obj.PropTimestamps["width"] = incomingTs
			}
		}

		if op.Height != nil && isFinite(*op.Height) {
			incomingTs := resolveFieldTimestamp(op.Timestamps, "height", "", writerID, fallbackTs)
			if ShouldWinLww(incomingTs, getExistingFieldTimestamp(obj, "height", "")) {
				obj.Height = math.Max(1.0, *op.Height)
				obj.PropTimestamps["height"] = incomingTs
			}
		}

		if op.Rotation != nil && isFinite(*op.Rotation) {
			incomingTs := resolveFieldTimestamp(op.Timestamps, "rotation", "", writerID, fallbackTs)
			if ShouldWinLww(incomingTs, getExistingFieldTimestamp(obj, "rotation", "")) {
				obj.Rotation = *op.Rotation
				obj.PropTimestamps["rotation"] = incomingTs
			}
		}

		if len(op.Props) > 0 {
			for propKey, propValue := range op.Props {
				trimmedKey := strings.TrimSpace(propKey)
				if trimmedKey == "" {
					continue
				}
				incomingTs := resolvePropTimestamp(op.Timestamps, trimmedKey, writerID, fallbackTs)
				existingTs := getExistingPropTimestamp(obj, trimmedKey)
				if ShouldWinLww(incomingTs, existingTs) {
					obj.Props[trimmedKey] = cloneRawMessage(propValue)
					obj.PropTimestamps["props."+trimmedKey] = incomingTs
				}
			}
		}

		if op.Deleted != nil {
			incomingDelTs := normalizeTimestamp(op.DeletedTs, writerID)
			var delTs LwwTimestamp
			if incomingDelTs != nil {
				delTs = *incomingDelTs
			} else {
				delTs = resolveFieldTimestamp(op.Timestamps, "deleted", "", writerID, fallbackTs)
			}
			if ShouldWinLww(delTs, obj.DeletedTs) {
				obj.Deleted = *op.Deleted
				tsCopy := delTs
				obj.DeletedTs = &tsCopy
				obj.PropTimestamps["deleted"] = delTs
			}
		}

		if strings.TrimSpace(obj.SortKey) == "" {
			obj.SortKey = GenerateDeterministicSortKey(st.objects, obj.ParentID, obj.ID)
			if _, ok := obj.PropTimestamps["sort_key"]; !ok {
				obj.PropTimestamps["sort_key"] = fallbackTs
			}
		}

		obj.UpdatedAtUnixMs = nowMs
		acceptedIDs = append(acceptedIDs, clientOpID)
		acceptedOps = append(acceptedOps, op)
		dirtyIDs[objectID] = struct{}{}
	}

	var persistErr error
	if len(acceptedIDs) > 0 {
		st.board.Seq++
		st.board.UpdatedAtUnixMs = nowMs

		dirtyList := make([]*BoardObject, 0, len(dirtyIDs))
		for id := range dirtyIDs {
			dirtyList = append(dirtyList, st.objects[id])
		}
		opEntry := OpLogEntry{
			BoardID:         boardID,
			Seq:             st.board.Seq,
			ClientID:        writerID,
			ActorKind:       actorKind,
			Ops:             acceptedOps,
			AcceptedOpIDs:   acceptedIDs,
			CreatedAtUnixMs: nowMs,
		}
		persistErr = c.store.PersistOpsBatch(ctx, st.board, dirtyList, opEntry)
		if persistErr != nil {
			st.loaded = false
		}
	}

	resultingSeq := st.board.Seq
	touchedObjects := make(map[string]BoardObject, len(dirtyIDs))
	for id := range dirtyIDs {
		if obj, ok := st.objects[id]; ok {
			touchedObjects[id] = cloneBoardObject(obj)
		}
	}
	st.mu.Unlock()

	if persistErr != nil {
		return OpsResponse{}, persistErr
	}

	if len(acceptedIDs) > 0 && c.presenceHub.HasOpenPeers(boardID) {
		c.presenceHub.Broadcast(boardID, map[string]any{
			"type":            "ops_broadcast",
			"board_id":        boardID,
			"client_id":       writerID,
			"actor_kind":      actorKind,
			"seq":             resultingSeq,
			"accepted_op_ids": acceptedIDs,
			"objects":         touchedObjects,
		}, senderConnectionID)
	}

	return OpsResponse{
		BoardID:       boardID,
		Seq:           resultingSeq,
		AcceptedOpIDs: acceptedIDs,
		RejectedOps:   rejectedOps,
		Objects:       touchedObjects,
	}, nil
}

// PromoteProposal lets a human collaborator accept (accept=true) or dismiss (accept=false)
// an AI-created proposal object via the standard LWW path.
func (c *Coordinator) PromoteProposal(ctx context.Context, boardID, objectID, humanClientID string, accept bool) (OpsResponse, error) {
	objectID = strings.TrimSpace(objectID)
	if objectID == "" {
		return OpsResponse{}, ErrObjectNotFound
	}
	humanClientID = strings.TrimSpace(humanClientID)
	if humanClientID == "" {
		humanClientID = "owner"
	}

	op := PropertyOp{
		ClientOpID: newCanvasID("promote_"),
		ObjectID:   objectID,
		Props:      map[string]json.RawMessage{},
	}
	if accept {
		op.Props["proposal"] = json.RawMessage(`false`)
		op.Props["proposal_status"] = json.RawMessage(`"accepted"`)
	} else {
		del := true
		op.Deleted = &del
		op.Props["proposal_status"] = json.RawMessage(`"dismissed"`)
	}

	return c.ApplyOps(ctx, boardID, OpsRequest{
		ClientID:  humanClientID,
		ActorKind: ActorHuman,
		Ops:       []PropertyOp{op},
	}, "")
}

// CreateComment creates a spatial comment pin on boardID (idempotent by pin_id).
func (c *Coordinator) CreateComment(ctx context.Context, boardID string, req CreateCommentRequest) (CommentPin, error) {
	boardID = strings.TrimSpace(boardID)
	body := strings.TrimSpace(req.Body)
	if body == "" {
		return CommentPin{}, fmt.Errorf("%w: comment body is required", ErrInvalidInput)
	}
	if !isFinite(req.X) || !isFinite(req.Y) {
		return CommentPin{}, fmt.Errorf("%w: comment coordinates x and y must be finite", ErrInvalidInput)
	}

	st := c.getOrCreateState(boardID)
	st.mu.Lock()
	if err := c.ensureLoadedLocked(ctx, boardID, st); err != nil {
		st.mu.Unlock()
		return CommentPin{}, err
	}

	pinID := strings.TrimSpace(req.PinID)
	if pinID == "" {
		pinID = newCanvasID("pin_")
	}
	if existing, ok := st.comments[pinID]; ok {
		cp := cloneCommentPin(existing)
		st.mu.Unlock()
		return cp, nil
	}

	nowMs := c.nowFn().UnixMilli()
	authorID := strings.TrimSpace(req.AuthorID)
	if authorID == "" {
		authorID = "owner"
	}
	authorName := strings.TrimSpace(req.AuthorName)
	if authorName == "" {
		authorName = "User"
	}
	var objID *string
	if req.ObjectID != nil && strings.TrimSpace(*req.ObjectID) != "" {
		v := strings.TrimSpace(*req.ObjectID)
		objID = &v
	}

	pin := CommentPin{
		PinID:           pinID,
		BoardID:         boardID,
		ObjectID:        objID,
		X:               req.X,
		Y:               req.Y,
		AuthorID:        authorID,
		AuthorName:      authorName,
		AuthorKind:      NormalizeActorKind(req.AuthorKind),
		Body:            body,
		Mentions:        normalizeMentions(req.Mentions),
		Replies:         []CommentReply{},
		Resolved:        false,
		CreatedAtUnixMs: nowMs,
		UpdatedAtUnixMs: nowMs,
	}

	st.board.Seq++
	st.board.UpdatedAtUnixMs = nowMs
	st.comments[pinID] = pin
	seq := st.board.Seq
	boardCopy := st.board
	created := cloneCommentPin(pin)
	err := c.store.PersistCommentUpsert(ctx, boardCopy, pin)
	if err != nil {
		st.loaded = false
	}
	st.mu.Unlock()
	if err != nil {
		return CommentPin{}, err
	}

	if c.presenceHub.HasOpenPeers(boardID) {
		c.presenceHub.Broadcast(boardID, map[string]any{
			"type":     "comment_broadcast",
			"action":   "created",
			"board_id": boardID,
			"seq":      seq,
			"comment":  created,
		}, "")
	}
	return created, nil
}

// AddCommentReply appends a reply to an existing comment pin (idempotent by reply_id).
func (c *Coordinator) AddCommentReply(ctx context.Context, boardID, pinID string, req ReplyCommentRequest) (CommentPin, error) {
	boardID = strings.TrimSpace(boardID)
	pinID = strings.TrimSpace(pinID)
	body := strings.TrimSpace(req.Body)
	if pinID == "" {
		return CommentPin{}, ErrCommentNotFound
	}
	if body == "" {
		return CommentPin{}, fmt.Errorf("%w: reply body is required", ErrInvalidInput)
	}

	st := c.getOrCreateState(boardID)
	st.mu.Lock()
	if err := c.ensureLoadedLocked(ctx, boardID, st); err != nil {
		st.mu.Unlock()
		return CommentPin{}, err
	}
	existing, ok := st.comments[pinID]
	if !ok {
		st.mu.Unlock()
		return CommentPin{}, ErrCommentNotFound
	}

	replyID := strings.TrimSpace(req.ReplyID)
	if replyID == "" {
		replyID = newCanvasID("rep_")
	}
	alreadyPresent := false
	for _, r := range existing.Replies {
		if r.ReplyID == replyID {
			alreadyPresent = true
			break
		}
	}

	var persistErr error
	var seq int64
	if !alreadyPresent {
		nowMs := c.nowFn().UnixMilli()
		authorID := strings.TrimSpace(req.AuthorID)
		if authorID == "" {
			authorID = "owner"
		}
		authorName := strings.TrimSpace(req.AuthorName)
		if authorName == "" {
			authorName = "User"
		}
		reply := CommentReply{
			ReplyID:         replyID,
			AuthorID:        authorID,
			AuthorName:      authorName,
			AuthorKind:      NormalizeActorKind(req.AuthorKind),
			Body:            body,
			Mentions:        normalizeMentions(req.Mentions),
			CreatedAtUnixMs: nowMs,
		}
		updated := cloneCommentPin(existing)
		updated.Replies = append(updated.Replies, reply)
		updated.UpdatedAtUnixMs = nowMs

		st.board.Seq++
		st.board.UpdatedAtUnixMs = nowMs
		st.comments[pinID] = updated
		existing = updated
		persistErr = c.store.PersistCommentUpsert(ctx, st.board, updated)
		if persistErr != nil {
			st.loaded = false
		}
	}
	seq = st.board.Seq
	result := cloneCommentPin(existing)
	st.mu.Unlock()

	if persistErr != nil {
		return CommentPin{}, persistErr
	}
	if !alreadyPresent && c.presenceHub.HasOpenPeers(boardID) {
		c.presenceHub.Broadcast(boardID, map[string]any{
			"type":     "comment_broadcast",
			"action":   "replied",
			"board_id": boardID,
			"seq":      seq,
			"comment":  result,
		}, "")
	}
	return result, nil
}

// PatchComment updates a comment pin's body, mentions, resolved flag, coordinates, or anchored object.
func (c *Coordinator) PatchComment(ctx context.Context, boardID, pinID string, req PatchCommentRequest) (CommentPin, error) {
	boardID = strings.TrimSpace(boardID)
	pinID = strings.TrimSpace(pinID)
	if pinID == "" {
		return CommentPin{}, ErrCommentNotFound
	}
	if req.Body != nil && strings.TrimSpace(*req.Body) == "" {
		return CommentPin{}, fmt.Errorf("%w: comment body cannot be empty", ErrInvalidInput)
	}
	if (req.X != nil && !isFinite(*req.X)) || (req.Y != nil && !isFinite(*req.Y)) {
		return CommentPin{}, fmt.Errorf("%w: comment coordinates must be finite", ErrInvalidInput)
	}

	st := c.getOrCreateState(boardID)
	st.mu.Lock()
	if err := c.ensureLoadedLocked(ctx, boardID, st); err != nil {
		st.mu.Unlock()
		return CommentPin{}, err
	}
	existing, ok := st.comments[pinID]
	if !ok {
		st.mu.Unlock()
		return CommentPin{}, ErrCommentNotFound
	}

	nowMs := c.nowFn().UnixMilli()
	updated := cloneCommentPin(existing)
	if req.Body != nil {
		updated.Body = strings.TrimSpace(*req.Body)
	}
	if req.HasMentions || req.Mentions != nil {
		updated.Mentions = normalizeMentions(req.Mentions)
	}
	if req.Resolved != nil {
		updated.Resolved = *req.Resolved
	}
	if req.X != nil {
		updated.X = *req.X
	}
	if req.Y != nil {
		updated.Y = *req.Y
	}
	if req.HasObjectID || req.ObjectID != nil {
		if req.ObjectID == nil || strings.TrimSpace(*req.ObjectID) == "" {
			updated.ObjectID = nil
		} else {
			v := strings.TrimSpace(*req.ObjectID)
			updated.ObjectID = &v
		}
	}
	updated.UpdatedAtUnixMs = nowMs

	st.board.Seq++
	st.board.UpdatedAtUnixMs = nowMs
	st.comments[pinID] = updated
	seq := st.board.Seq
	result := cloneCommentPin(updated)
	err := c.store.PersistCommentUpsert(ctx, st.board, updated)
	if err != nil {
		st.loaded = false
	}
	st.mu.Unlock()

	if err != nil {
		return CommentPin{}, err
	}
	if c.presenceHub.HasOpenPeers(boardID) {
		c.presenceHub.Broadcast(boardID, map[string]any{
			"type":     "comment_broadcast",
			"action":   "updated",
			"board_id": boardID,
			"seq":      seq,
			"comment":  result,
		}, "")
	}
	return result, nil
}

// DeleteComment removes a comment pin from boardID.
func (c *Coordinator) DeleteComment(ctx context.Context, boardID, pinID string) (bool, int64, error) {
	boardID = strings.TrimSpace(boardID)
	pinID = strings.TrimSpace(pinID)
	if pinID == "" {
		return false, 0, nil
	}

	st := c.getOrCreateState(boardID)
	st.mu.Lock()
	if err := c.ensureLoadedLocked(ctx, boardID, st); err != nil {
		st.mu.Unlock()
		return false, 0, err
	}
	if _, ok := st.comments[pinID]; !ok {
		seq := st.board.Seq
		st.mu.Unlock()
		return false, seq, nil
	}
	delete(st.comments, pinID)
	nowMs := c.nowFn().UnixMilli()
	st.board.Seq++
	st.board.UpdatedAtUnixMs = nowMs
	seq := st.board.Seq
	err := c.store.PersistCommentDelete(ctx, st.board, pinID)
	if err != nil {
		st.loaded = false
	}
	st.mu.Unlock()

	if err != nil {
		return false, 0, err
	}
	if c.presenceHub.HasOpenPeers(boardID) {
		c.presenceHub.Broadcast(boardID, map[string]any{
			"type":     "comment_broadcast",
			"action":   "deleted",
			"board_id": boardID,
			"seq":      seq,
			"pin_id":   pinID,
		}, "")
	}
	return true, seq, nil
}

// PublishFromOffice publishes a personal Office board into Denv (or merges into an existing linked board)
// using the exact same LWW engine so one-click publish & bidirectional sync converge deterministically.
func (c *Coordinator) PublishFromOffice(ctx context.Context, req PublishBoardRequest) (BoardSnapshot, error) {
	spaceID := strings.TrimSpace(req.SpaceID)
	sourceNodeID := strings.TrimSpace(req.SourceNodeID)
	sourceOfficeBoardID := strings.TrimSpace(req.SourceOfficeBoardID)
	if spaceID == "" || sourceNodeID == "" || sourceOfficeBoardID == "" {
		return BoardSnapshot{}, fmt.Errorf("%w: space_id, source_node_id, and source_office_board_id are required", ErrInvalidInput)
	}

	syncMode := SyncModePublished
	if req.Bidirectional {
		syncMode = SyncModeBidirectional
	}

	boardID := strings.TrimSpace(req.BoardID)
	var existing BoardRecord
	var err error
	if boardID != "" {
		existing, err = c.store.GetBoard(ctx, boardID)
	} else {
		existing, err = c.store.FindBoardByOfficeSource(ctx, sourceNodeID, sourceOfficeBoardID)
		if err == nil {
			boardID = existing.BoardID
		}
	}

	if errors.Is(err, ErrBoardNotFound) {
		created, cerr := c.CreateBoard(ctx, CreateBoardRequest{
			BoardID:             boardID,
			SpaceID:             spaceID,
			ProjectID:           req.ProjectID,
			ChannelID:           req.ChannelID,
			Title:               req.Title,
			OwnerUserID:         req.OwnerUserID,
			SourceNodeID:        sourceNodeID,
			SourceOfficeBoardID: sourceOfficeBoardID,
			SyncMode:            syncMode,
		})
		if cerr != nil {
			return BoardSnapshot{}, cerr
		}
		boardID = created.BoardID
	} else if err != nil {
		return BoardSnapshot{}, err
	} else {
		// Update board sync metadata if changed.
		st := c.getOrCreateState(boardID)
		st.mu.Lock()
		if lerr := c.ensureLoadedLocked(ctx, boardID, st); lerr != nil {
			st.mu.Unlock()
			return BoardSnapshot{}, lerr
		}
		if strings.TrimSpace(req.Title) != "" {
			st.board.Title = strings.TrimSpace(req.Title)
		}
		if strings.TrimSpace(req.ProjectID) != "" {
			st.board.ProjectID = strings.TrimSpace(req.ProjectID)
		}
		st.board.SyncMode = syncMode
		st.board.SourceNodeID = sourceNodeID
		st.board.SourceOfficeBoardID = sourceOfficeBoardID
		st.board.UpdatedAtUnixMs = c.nowFn().UnixMilli()
		uerr := c.store.UpsertBoard(ctx, st.board)
		st.mu.Unlock()
		if uerr != nil {
			return BoardSnapshot{}, uerr
		}
	}

	// Merge objects via LWW preserving exact PropTimestamps and DeletedTs.
	if len(req.Objects) > 0 {
		ops := make([]PropertyOp, 0, len(req.Objects))
		for i, obj := range req.Objects {
			kind := obj.Kind
			sortKey := obj.SortKey
			x, y, w, h, rot := obj.X, obj.Y, obj.Width, obj.Height, obj.Rotation
			del := obj.Deleted
			op := PropertyOp{
				ClientOpID:  fmt.Sprintf("office-publish-%d-%s", i, obj.ID),
				ObjectID:    obj.ID,
				Kind:        &kind,
				ParentID:    obj.ParentID,
				HasParentID: true,
				SortKey:     &sortKey,
				X:           &x,
				Y:           &y,
				Width:       &w,
				Height:      &h,
				Rotation:    &rot,
				Props:       obj.Props,
				Timestamps:  obj.PropTimestamps,
				Deleted:     &del,
				DeletedTs:   obj.DeletedTs,
			}
			ops = append(ops, op)
		}
		if _, err := c.ApplyOps(ctx, boardID, OpsRequest{
			ClientID:  "office-node:" + sourceNodeID,
			ActorKind: ActorHuman,
			Ops:       ops,
		}, ""); err != nil {
			return BoardSnapshot{}, err
		}
	}

	// Merge comment pins and replies idempotently.
	for _, pin := range req.Comments {
		_, err := c.CreateComment(ctx, boardID, CreateCommentRequest{
			PinID:      pin.PinID,
			ObjectID:   pin.ObjectID,
			X:          pin.X,
			Y:          pin.Y,
			AuthorID:   pin.AuthorID,
			AuthorName: pin.AuthorName,
			AuthorKind: pin.AuthorKind,
			Body:       pin.Body,
			Mentions:   pin.Mentions,
		})
		if err != nil {
			return BoardSnapshot{}, err
		}
		for _, rep := range pin.Replies {
			if _, err := c.AddCommentReply(ctx, boardID, pin.PinID, ReplyCommentRequest{
				ReplyID:    rep.ReplyID,
				AuthorID:   rep.AuthorID,
				AuthorName: rep.AuthorName,
				AuthorKind: rep.AuthorKind,
				Body:       rep.Body,
				Mentions:   rep.Mentions,
			}); err != nil {
				return BoardSnapshot{}, err
			}
		}
	}

	return c.GetSnapshot(ctx, boardID, false)
}

// SyncPull returns incremental op-log entries since sinceSeq (or a full snapshot when sinceSeq <= 0).
func (c *Coordinator) SyncPull(ctx context.Context, boardID string, sinceSeq int64, limit int) (SyncPullResponse, error) {
	boardID = strings.TrimSpace(boardID)
	snap, err := c.GetSnapshot(ctx, boardID, true)
	if err != nil {
		return SyncPullResponse{}, err
	}
	if sinceSeq <= 0 {
		return SyncPullResponse{
			BoardID:  boardID,
			FromSeq:  0,
			HeadSeq:  snap.Seq,
			Entries:  []OpLogEntry{},
			Snapshot: &snap,
		}, nil
	}
	entries, err := c.store.ListOpsSince(ctx, boardID, sinceSeq, limit)
	if err != nil {
		return SyncPullResponse{}, err
	}
	return SyncPullResponse{
		BoardID: boardID,
		FromSeq: sinceSeq,
		HeadSeq: snap.Seq,
		Entries: entries,
	}, nil
}

// SyncPush applies an incoming bidirectional sync batch through the authoritative LWW engine.
func (c *Coordinator) SyncPush(ctx context.Context, boardID string, req OpsRequest, senderConnectionID string) (OpsResponse, error) {
	return c.ApplyOps(ctx, boardID, req, senderConnectionID)
}

// --- AI Polite Proposal-Layer Helpers ---

func isAIProposalObject(obj *BoardObject) bool {
	if obj == nil || len(obj.Props) == 0 {
		return false
	}
	raw, ok := obj.Props["proposal"]
	if !ok {
		return false
	}
	var isProp bool
	if err := json.Unmarshal(raw, &isProp); err == nil && isProp {
		return true
	}
	return false
}

func isCandidateInAuthorizedSection(candidateParentID *string, policy *AIWritePolicy, objects map[string]*BoardObject) bool {
	if policy == nil || len(policy.AllowedTargetSectionIDs) == 0 || candidateParentID == nil || *candidateParentID == "" {
		return false
	}
	for _, secID := range policy.AllowedTargetSectionIDs {
		secID = strings.TrimSpace(secID)
		if secID == "" {
			continue
		}
		if *candidateParentID == secID || IsDescendantOf(*candidateParentID, secID, objects) {
			return true
		}
	}
	return false
}

func canAIMutateExistingObject(existing *BoardObject, candidateParentID *string, policy *AIWritePolicy, objects map[string]*BoardObject) bool {
	// AI can always refine its own pending proposal object (human drag lock was already checked above).
	if isAIProposalObject(existing) {
		return true
	}
	if policy == nil {
		return false
	}
	if policy.AllowDirectMutation {
		return true
	}
	for _, secID := range policy.AllowedTargetSectionIDs {
		secID = strings.TrimSpace(secID)
		if secID == "" {
			continue
		}
		if IsDescendantOf(existing.ID, secID, objects) {
			return true
		}
	}
	// Do not allow silently hijacking an existing human object into an authorized section.
	_ = candidateParentID
	return false
}

func tagOpAsProposal(op PropertyOp, writerID string) PropertyOp {
	cp := op
	cp.Props = make(map[string]json.RawMessage, len(op.Props)+3)
	for k, v := range op.Props {
		cp.Props[k] = cloneRawMessage(v)
	}
	cp.Props["proposal"] = json.RawMessage(`true`)
	if _, exists := cp.Props["proposal_status"]; !exists {
		cp.Props["proposal_status"] = json.RawMessage(`"pending"`)
	}
	if authorJSON, err := json.Marshal(writerID); err == nil {
		cp.Props["proposal_author"] = json.RawMessage(authorJSON)
	}
	return cp
}

func normalizeMentions(mentions []string) []string {
	if len(mentions) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(mentions))
	out := make([]string, 0, len(mentions))
	for _, m := range mentions {
		trimmed := strings.TrimSpace(m)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		if _, ok := seen[lower]; ok {
			continue
		}
		seen[lower] = struct{}{}
		out = append(out, trimmed)
		if len(out) >= 32 {
			break
		}
	}
	return out
}
