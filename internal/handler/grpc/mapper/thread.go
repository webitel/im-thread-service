package mapper

import (
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	impb "github.com/webitel/im-thread-service/gen/go/thread/v1"
	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/service/dto"
)

type ThreadInConverter struct{}

func (s *ThreadInConverter) ConvertGet(in *impb.GetThreadRequest) (*dto.ThreadGetRequest, error) {
	id, err := uuid.Parse(in.GetId())
	if err != nil {
		return nil, errors.InvalidArgument("invalid thread id format", errors.WithCause(err))
	}

	callerID, err := parseCallerID(in.GetCallerId())
	if err != nil {
		return nil, err
	}

	return &dto.ThreadGetRequest{
		ID:       id,
		DomainID: int(in.GetDomainId()),
		Fields:   in.GetFields(),
		CallerID: callerID,
	}, nil
}

func (s *ThreadInConverter) ConvertSearch(in *impb.ThreadSearchRequest) (*dto.ThreadSearchRequest, error) {
	ids, err := convertToUUIDs(in.GetIds())
	if err != nil {
		return nil, err
	}

	owners, err := convertToUUIDs(in.GetOwners())
	if err != nil {
		return nil, err
	}

	var domains []int
	for _, domain := range in.GetDomainIds() {
		domains = append(domains, int(domain))
	}

	members, err := convertToUUIDs(in.GetMemberIds())
	if err != nil {
		return nil, err
	}

	selfID, err := uuid.Parse(in.GetSelfId())
	if err != nil {
		return nil, errors.InvalidArgument("invalid self_id format", errors.WithCause(err))
	}

	cursor, err := threadSearchCursorFromProto(in.GetCursor())
	if err != nil {
		return nil, err
	}

	return &dto.ThreadSearchRequest{
		Fields:       in.GetFields(),
		Q:            in.GetQ(),
		QScope:       convertQueryScope(in.GetQScope()),
		Sort:         in.GetSort(),
		Page:         int(in.GetPage()),
		Cursor:       cursor,
		Size:         int(in.GetSize()),
		IDs:          ids,
		DomainIDs:    domains,
		Kinds:        s.convertThreadKinds(in.GetKinds()),
		Owners:       owners,
		SelfID:       selfID,
		ContactIDs:   members,
		Participants: convertParticipants(in.GetParticipants()),
		Tags:         in.GetTags(),
		ExcludeTags:  in.GetExcludeTags(),
		Unread:       in.GetUnread(),
		Queued:       in.GetQueued(),
		SystemCall:   in.GetSystemCall(),
	}, nil
}

func convertQueryScope(in impb.ThreadSearchQueryScope) model.ThreadSearchQueryScope {
	if in == impb.ThreadSearchQueryScope_THREAD_SEARCH_QUERY_SCOPE_COUNTERPARTS {
		return model.ThreadSearchQueryScopeCounterparts
	}

	return model.ThreadSearchQueryScopeAll
}

// threadSearchCursorFromProto maps the proto search cursor to its model form; nil means the first page.
func threadSearchCursorFromProto(in *impb.ThreadSearchCursorRequest) (*model.Cursor, error) {
	if in == nil {
		return nil, nil //nolint:nilnil // no cursor means the first page
	}

	id, err := uuid.Parse(in.GetId())
	if err != nil {
		return nil, errors.InvalidArgument("invalid cursor id", errors.WithCause(err), errors.WithID("grpc.mapper.thread.search_cursor"))
	}

	return &model.Cursor{ID: id, Value: in.Value}, nil
}

// ThreadSearchCursorToProto maps the model search cursor to its proto form; nil stays nil.
func ThreadSearchCursorToProto(in *model.Cursor) *impb.ThreadSearchCursorResponse {
	if in == nil {
		return nil
	}

	return &impb.ThreadSearchCursorResponse{Id: in.ID.String(), Value: in.Value}
}

// convertParticipants maps proto (iss, sub) identities to their DTO form.
func convertParticipants(in []*impb.ContactIdentity) []dto.ContactIdentity {
	if len(in) == 0 {
		return nil
	}

	participants := make([]dto.ContactIdentity, 0, len(in))
	for _, p := range in {
		participants = append(participants, dto.ContactIdentity{
			Sub: p.GetSub(),
			Iss: p.GetIss(),
		})
	}

	return participants
}

func (s *ThreadInConverter) convertThreadKinds(kinds []impb.ThreadKind) []model.ThreadKind {
	if kinds == nil {
		return nil
	}

	out := make([]model.ThreadKind, len(kinds))
	for i, kind := range kinds {
		out[i] = model.ThreadKind(kind)
	}

	return out
}

func (s *ThreadInConverter) ConvertCountersRequest(in *impb.GetCountersRequest) (*dto.ThreadCountersRequest, error) {
	selfID, err := uuid.Parse(in.GetSelfId())
	if err != nil {
		return nil, errors.InvalidArgument("invalid self id", errors.WithCause(err), errors.WithID("mapper.convert_counters_request.self_id"))
	}

	return &dto.ThreadCountersRequest{
		SelfID:   selfID,
		DomainID: in.GetDomainId(),
		Kinds:    s.convertThreadKinds(in.GetKinds()),
	}, nil
}

func (s *ThreadInConverter) ConvertSearchLeft(in *impb.SearchLeftRequest) (*dto.SearchLeftRequest, error) {
	memberID, err := uuid.Parse(in.GetMemberId())
	if err != nil {
		return nil, errors.InvalidArgument("invalid member_id format", errors.WithCause(err))
	}

	ids, err := convertToUUIDs(in.GetIds())
	if err != nil {
		return nil, errors.InvalidArgument("invalid ids format", errors.WithCause(err))
	}

	return &dto.SearchLeftRequest{
		Fields:   in.GetFields(),
		MemberID: memberID,
		DomainID: int(in.GetDomainId()),
		Kinds:    s.convertThreadKinds(in.GetKinds()),
		Tags:     in.GetTags(),
		IDs:      ids,
		Q:        in.GetQ(),
		QScope:   convertQueryScope(in.GetQScope()),
		Size:     int(in.GetSize()),
		Sort:     in.GetSort(),
		Page:     int(in.GetPage()),
	}, nil
}

// convertQueueInfo maps an optional call_center queue; nil when absent or id is not set.
func convertQueueInfo(q *impb.ThreadQueue) *model.QueueInfo {
	if q == nil || q.GetId() <= 0 {
		return nil
	}

	return &model.QueueInfo{ID: q.GetId(), Name: q.GetName()}
}

func (s *ThreadInConverter) ConvertAddMemberRequest(in *impb.AddMemberRequest) (*dto.AddMemberRequest, error) {
	threadID, err := uuid.Parse(in.GetThreadId())
	if err != nil {
		return nil, err
	}

	newContactID, err := uuid.Parse(in.GetNewMemberContactId())
	if err != nil {
		return nil, err
	}

	converted := &dto.AddMemberRequest{
		ThreadID:           threadID,
		NewMemberContactID: newContactID,
		NewMemberRole:      s.convertMemberRole(in.GetRole()),
		DomainID:           int(in.GetDomainId()),
		SystemCall:         in.GetSystemCall(),
		Queue:              convertQueueInfo(in.GetQueue()),
	}

	if in.InitiatorContactId != nil {
		initiatorContactID, err := uuid.Parse(in.GetInitiatorContactId())
		if err != nil {
			return nil, err
		}

		converted.InitiatorContactID = initiatorContactID
	}

	if in.AutoLeave != nil {
		v := in.GetAutoLeave()
		converted.AutoLeave = &v
	}

	return converted, nil
}

func (s *ThreadInConverter) ConvertTransferThreadRequest(in *impb.TransferRequest) (*dto.TransferThreadRequest, error) {
	threadID, err := uuid.Parse(in.GetThreadId())
	if err != nil {
		return nil, err
	}

	newContactID, err := uuid.Parse(in.GetNewMemberContactId())
	if err != nil {
		return nil, err
	}

	initiatorContactID, err := uuid.Parse(in.GetInitiatorContactId())
	if err != nil {
		return nil, err
	}

	converted := &dto.TransferThreadRequest{
		ThreadID:           threadID,
		NewMemberContactID: newContactID,
		NewMemberRole:      s.convertMemberRole(in.GetRole()),
		InitiatorContactID: initiatorContactID,
		TargetIsBot:        in.GetTargetIsBot(),
		Queue:              convertQueueInfo(in.GetQueue()),
	}

	if in.AutoLeave != nil {
		v := in.GetAutoLeave()
		converted.AutoLeave = &v
	}

	return converted, nil
}

func (s *ThreadInConverter) ConvertRemoveMemberRequest(in *impb.RemoveMemberRequest) (*dto.RemoveMemberRequest, error) {
	targetMemberID, err := uuid.Parse(in.GetTargetMemberId())
	if err != nil {
		return nil, err
	}

	converted := &dto.RemoveMemberRequest{
		TargetMemberID: targetMemberID,
		SystemCall:     in.GetSystemCall(),
	}

	if in.Reason != nil {
		reason := in.GetReason()
		converted.Reason = &reason
	}

	if in.InitiatorContactId != nil {
		initiatorContactID, err := uuid.Parse(in.GetInitiatorContactId())
		if err != nil {
			return nil, err
		}

		converted.InitiatorContactID = initiatorContactID
	}

	return converted, nil
}

func (s *ThreadInConverter) convertMemberRole(in impb.ThreadRole) model.ThreadRole {
	switch in {
	case impb.ThreadRole_ROLE_OWNER:
		return model.RoleOwner
	case impb.ThreadRole_ROLE_ADMIN:
		return model.RoleAdmin
	case impb.ThreadRole_ROLE_MEMBER:
		return model.RoleMember
	case impb.ThreadRole_ROLE_SUPERVISOR:
		return model.RoleSupervisor
	case impb.ThreadRole_ROLE_UNSPECIFIED:
		return model.UnspecifiedRole
	default:
		return model.UnspecifiedRole
	}
}

type ThreadOutConverter struct{}

// convertThreadHistoryMessage maps a thread preview message; nil in, nil out
// (also nil when its metadata cannot be converted).
func convertThreadHistoryMessage(threadID uuid.UUID, message *model.Message) *impb.HistoryMessage {
	if message == nil {
		return nil
	}

	msgMd, err := structpb.NewStruct(message.Metadata)
	if err != nil {
		return nil
	}

	return &impb.HistoryMessage{
		Id:          message.ID.String(),
		ThreadId:    threadID.String(),
		SenderId:    message.SenderID.String(),
		Type:        int32(message.Type),
		Body:        message.Body,
		Metadata:    msgMd,
		CreatedAt:   message.CreatedAtUnixMillis(),
		UpdatedAt:   message.UpdatedAtUnixMillis(),
		Documents:   mapDocs(message.Documents),
		Images:      mapImages(message.Images),
		Location:    mapLocation(message.Location),
		Contact:     mapContact(message.Contact),
		System:      mapSystem(message.System),
		Interactive: mapInteractive(message.Interactive),
		Failures:    mapDeliveryFailures(message.Failures),
	}
}

func (s *ThreadOutConverter) ConvertToThread(source *model.Thread) *impb.Thread {
	if source == nil {
		return nil
	}

	lastMsg := convertThreadHistoryMessage(source.ID, source.LastMessage)
	if source.LastMessage != nil && lastMsg == nil {
		return nil
	}

	lastContentMsg := convertThreadHistoryMessage(source.ID, source.LastContentMessage)
	if source.LastContentMessage != nil && lastContentMsg == nil {
		return nil
	}

	var vars *impb.ThreadVariables
	if source.Variables != nil {
		vars = MapThreadVariablesToProto(source.Variables)
	}

	thread := &impb.Thread{
		Id:           source.ID.String(),
		DomainId:     int32(source.DomainID),
		CreatedAt:    source.CreatedAtUnix(),
		UpdatedAt:    source.UpdatedAtUnix(),
		Kind:         impb.ThreadKind(source.Kind),
		Subject:      source.Subject,
		Description:  source.Description,
		Members:      s.convertThreadMembers(source.Members, source.BotControllerID),
		LastMsg:      lastMsg,
		Variables:    vars,
		UnreadCount:  int32(source.UnreadCount),
		Tags:         s.convertThreadTags(source.Tags),
		ReadStates:   convertMemberReadStates(source.ReadStates),
		CrmContactId: source.CRMContactID,
	}

	thread.LastContentMsg = lastContentMsg

	if source.JoinedAt != nil && !source.JoinedAt.IsZero() {
		thread.JoinedAt = source.JoinedAt.UnixMilli()
	}

	if source.ThreadID != uuid.Nil && source.ThreadID != source.ID {
		thread.ThreadId = source.ThreadID.String()
	}

	if source.BotControllerID != nil {
		thread.BotControllerMemberId = source.BotControllerID.String()
	}

	if source.OwnerBotID != nil {
		thread.OwnerBotMemberId = source.OwnerBotID.String()
	}

	if source.Source != nil {
		thread.Source = &impb.ThreadSource{
			Id:   source.Source.ID,
			Name: source.Source.Name,
			Type: source.Source.Type,
		}
	}

	if source.Queue != nil {
		thread.Queue = &impb.ThreadQueue{
			Id:   source.Queue.ID,
			Name: source.Queue.Name,
		}
	}

	return thread
}

func (s *ThreadOutConverter) convertThreadMembers(members []*model.ThreadDialog, botControllerID *uuid.UUID) []*impb.ThreadMember {
	if members == nil {
		return nil
	}

	out := make([]*impb.ThreadMember, len(members))
	for i, member := range members {
		out[i] = &impb.ThreadMember{
			Id:                 member.ID.String(),
			ContactId:          member.ContactID.String(),
			Role:               s.ConvertThreadRole(member.ThreadRole),
			IsBot:              member.IsBot,
			AutoLeave:          member.AutoLeave,
			IsActiveController: botControllerID != nil && member.ID == *botControllerID,
		}
		if member.Via != nil {
			out[i].Via = *member.Via
		}
	}

	return out
}

// convertMemberReadStates maps the per-member delivery/read horizons onto the
// shared proto MemberReadState — the same type GetThreadUpdates returns.
func convertMemberReadStates(states []model.MemberReadState) []*impb.MemberReadState {
	if len(states) == 0 {
		return nil
	}

	out := make([]*impb.MemberReadState, 0, len(states))
	for _, st := range states {
		out = append(out, &impb.MemberReadState{
			MemberId:         st.MemberID.String(),
			DeliveredUpToSeq: st.DeliveredUpToSeq,
			ReadUpToSeq:      st.ReadUpToSeq,
		})
	}

	return out
}

func (s *ThreadOutConverter) convertThreadTags(tags []*model.ThreadTag) []*impb.ChatTag {
	if len(tags) == 0 {
		return nil
	}

	out := make([]*impb.ChatTag, 0, len(tags))
	for _, t := range tags {
		out = append(out, ConvertToChatTag(t))
	}

	return out
}

func (s *ThreadOutConverter) ConvertThreadRole(in model.ThreadRole) impb.ThreadRole {
	switch in {
	case model.RoleOwner:
		return impb.ThreadRole_ROLE_OWNER
	case model.RoleAdmin:
		return impb.ThreadRole_ROLE_ADMIN
	case model.RoleMember:
		return impb.ThreadRole_ROLE_MEMBER
	case model.RoleSupervisor:
		return impb.ThreadRole_ROLE_SUPERVISOR
	case model.UnspecifiedRole:
		return impb.ThreadRole_ROLE_UNSPECIFIED
	default:
		return impb.ThreadRole_ROLE_UNSPECIFIED
	}
}

func MapSetVariablesRequestToCommand(req *impb.SetVariablesRequest) (*model.SetThreadVariablesCommand, error) {
	errorsIDWrapper := errors.WithID("grpc.thread.SetVariables")

	threadID, err := uuid.Parse(req.GetThreadId())
	if err != nil {
		return nil, errors.InvalidArgument("invalid originator uuid format", errors.WithCause(err), errorsIDWrapper)
	}

	originator, err := uuid.Parse(req.GetMemberId())
	if err != nil {
		return nil, errors.InvalidArgument("invalid originator uuid format", errors.WithCause(err), errorsIDWrapper)
	}

	vars := make(map[string]model.VariableEntry)
	for _, v := range req.GetVariables() {
		vars[v.GetKey()] = model.VariableEntry{
			Value: v.GetValue().AsInterface(),
			SetBy: originator,
		}
	}

	return &model.SetThreadVariablesCommand{
		Member: originator,
		Variables: &model.ThreadVariables{
			ThreadID:  threadID,
			Variables: vars,
		},
		Scope: MapVariableScopeFromProto(req.GetScope()),
	}, nil
}

func MapVariableScopeFromProto(scope impb.VariableScope) model.VariableScope {
	switch scope {
	case impb.VariableScope_VARIABLE_SCOPE_CONVERSATION:
		return model.VariableScopeConversation
	case impb.VariableScope_VARIABLE_SCOPE_THREAD:
		return model.VariableScopeThread
	case impb.VariableScope_VARIABLE_SCOPE_UNSPECIFIED:
		return model.VariableScopeUnspecified
	default:
		return model.VariableScopeUnspecified
	}
}

func MapVariableScopeToProto(scope model.VariableScope) impb.VariableScope {
	switch scope {
	case model.VariableScopeConversation:
		return impb.VariableScope_VARIABLE_SCOPE_CONVERSATION
	case model.VariableScopeThread:
		return impb.VariableScope_VARIABLE_SCOPE_THREAD
	case model.VariableScopeUnspecified:
		return impb.VariableScope_VARIABLE_SCOPE_UNSPECIFIED
	default:
		return impb.VariableScope_VARIABLE_SCOPE_UNSPECIFIED
	}
}

func MapThreadVariablesToProto(vars *model.ThreadVariables) *impb.ThreadVariables {
	if vars == nil {
		return nil
	}

	protoVars := make(map[string]*impb.VariableEntry, len(vars.Variables))
	for k, v := range vars.Variables {
		value, err := structpb.NewValue(v.Value)
		if err != nil {
			continue
		}

		protoVars[k] = &impb.VariableEntry{
			Value: value,
			SetBy: v.SetBy.String(),
			SetAt: v.SetAt.UTC().UnixMilli(),
			Scope: MapVariableScopeToProto(v.Scope),
		}
	}

	var conversationID string
	if vars.ConversationID != nil {
		conversationID = vars.ConversationID.String()
	}

	return &impb.ThreadVariables{
		ThreadId:       vars.ThreadID.String(),
		Variables:      protoVars,
		ConversationId: conversationID,
	}
}

func MapSearchVariablesRequestToQuery(req *impb.SearchVariablesRequest) (model.GetThreadVariablesQuery, error) {
	var threadIDs uuid.UUIDs
	if len(req.GetThreadIds()) > 0 {
		threadIDs = make([]uuid.UUID, len(req.GetThreadIds()))
		for i, id := range req.GetThreadIds() {
			var err error

			threadIDs[i], err = uuid.Parse(id)
			if err != nil {
				return model.GetThreadVariablesQuery{}, errors.InvalidArgument("invalid thread id format", errors.WithCause(err))
			}
		}
	}

	callerID, err := parseCallerID(req.GetCallerId())
	if err != nil {
		return model.GetThreadVariablesQuery{}, err
	}

	return model.GetThreadVariablesQuery{
		Pagination: model.Pagination{
			Limit: int(req.GetSize()),
			Page:  int(req.GetPage()),
		},
		Fields:    req.GetFields(),
		ThreadIDs: threadIDs,
		CallerID:  callerID,
		DomainID:  int(req.GetDomainId()),
	}, nil
}

func MapLocateVariablesRequestToQuery(req *impb.LocateVariablesRequest) (model.LocateThreadVariablesQuery, error) {
	threadID, err := uuid.Parse(req.GetThreadId())
	if err != nil {
		return model.LocateThreadVariablesQuery{}, errors.InvalidArgument("invalid thread id format", errors.WithCause(err))
	}

	callerID, err := parseCallerID(req.GetCallerId())
	if err != nil {
		return model.LocateThreadVariablesQuery{}, err
	}

	var conversationID *uuid.UUID

	if raw := req.GetConversationId(); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return model.LocateThreadVariablesQuery{}, errors.InvalidArgument("invalid conversation id format", errors.WithCause(err))
		}

		conversationID = &id
	}

	return model.LocateThreadVariablesQuery{
		ThreadID:       threadID,
		CallerID:       callerID,
		DomainID:       int(req.GetDomainId()),
		ConversationID: conversationID,
	}, nil
}

func MapThreadVariablesPageToProto(page *model.Page[*model.ThreadVariables]) *impb.SearchVariablesResponse {
	items := make([]*impb.ThreadVariables, len(page.Items))
	for i, v := range page.Items {
		items[i] = MapThreadVariablesToProto(v)
	}

	return &impb.SearchVariablesResponse{
		Items: items,
		Next:  page.HasNext,
	}
}

func MapFlushVariablesRequestToCommand(req *impb.FlushVariablesRequest) (*model.FlushVariablesCommand, error) {
	threadID, err := uuid.Parse(req.GetThreadId())
	if err != nil {
		return nil, errors.InvalidArgument("invalid thread id format", errors.WithCause(err))
	}

	originator, err := uuid.Parse(req.GetMemberId())
	if err != nil {
		return nil, errors.InvalidArgument("invalid originator id format", errors.WithCause(err))
	}

	return &model.FlushVariablesCommand{
		ThreadID: threadID,
		Member:   originator,
		Keys:     req.GetKeys(),
		Scope:    MapVariableScopeFromProto(req.GetScope()),
	}, nil
}

func (s *ThreadInConverter) ConvertMergeContactThreadsRequest(in *impb.MergeContactThreadsRequest) (*dto.MergeContactThreadsRequest, error) {
	const errID = "grpc.thread.merge_contact_threads"

	sourceID, err := uuid.Parse(in.GetSourceContactId())
	if err != nil {
		return nil, errors.InvalidArgument("invalid source_contact_id", errors.WithCause(err), errors.WithID(errID))
	}

	targetID, err := uuid.Parse(in.GetTargetContactId())
	if err != nil {
		return nil, errors.InvalidArgument("invalid target_contact_id", errors.WithCause(err), errors.WithID(errID))
	}

	return &dto.MergeContactThreadsRequest{
		DomainID:        int(in.GetDomainId()),
		SourceContactID: sourceID,
		TargetContactID: targetID,
		SourceSub:       in.GetSourceSub(),
		SourceIss:       in.GetSourceIss(),
		TargetSub:       in.GetTargetSub(),
		TargetIss:       in.GetTargetIss(),
		TargetName:      in.GetTargetName(),
		AppID:           in.GetAppId(),
	}, nil
}

func (s *ThreadOutConverter) ConvertMergeContactThreadsResponse(results []*model.ThreadMergeResult) *impb.MergeContactThreadsResponse {
	out := &impb.MergeContactThreadsResponse{Results: make([]*impb.ThreadMergeResult, 0, len(results))}

	for _, r := range results {
		if r == nil {
			continue
		}

		absorbed := make([]string, 0, len(r.AbsorbedThreadIDs))
		for _, id := range r.AbsorbedThreadIDs {
			absorbed = append(absorbed, id.String())
		}

		out.Results = append(out.Results, &impb.ThreadMergeResult{
			SurvivorThreadId:  r.SurvivorThreadID.String(),
			AbsorbedThreadIds: absorbed,
			AlreadyDone:       r.AlreadyDone,
		})
	}

	return out
}
