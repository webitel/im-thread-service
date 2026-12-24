package mapper

import (
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/structpb"

	impb "github.com/webitel/im-thread-service/gen/go/thread/v1"
	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/service/dto"
	"github.com/webitel/im-thread-service/internal/utils"
	"github.com/webitel/im-thread-service/internal/utils/set"
)

// UpdatesHistoryInput looks up messages of a thread as the caller sees them in history:
// the given ids, or the newest one when ids is empty.
func UpdatesHistoryInput(threadID, callerID string, domainID int32, allow *impb.SystemMessageAllowList, messageIDs []string) *dto.HistoryMessageInputDTO {
	in := &dto.HistoryMessageInputDTO{
		ThreadIDs:                   utils.Map([]string{threadID}, utils.IDsParser),
		Size:                        max(len(messageIDs), 1),
		DomainID:                    int(domainID),
		CallerID:                    utils.IDsParser(callerID),
		SystemMessageAllowListTypes: systemMessageAllowListTypes(allow),
	}

	if len(messageIDs) > 0 {
		in.IDs = utils.Map(messageIDs, utils.IDsParser)
	}

	return in
}

func MapSearchMessageHistoryRequest2HistoryMessageInputDTO(mhr *impb.SearchMessageHistoryRequest) *dto.HistoryMessageInputDTO {
	var (
		ids       = utils.Map(mhr.GetIds(), utils.IDsParser)
		threadIDs = utils.Map([]string{mhr.GetThreadId()}, utils.IDsParser)
		senderIDs = utils.Map(mhr.GetSenderIds(), utils.IDsParser)
		types     = utils.Map(mhr.GetTypes(), func(i int32) int { return int(i) })
		cursor    *dto.HistoryMessageCursor
	)

	if mhr.GetCursor() != nil {
		cursor = new(dto.HistoryMessageCursor)
		{
			id, _ := uuid.Parse(mhr.GetCursor().GetId())
			cursor.ID = id
			cursor.Direction = mhr.GetCursor().GetBefore()
			cursor.Around = mhr.GetCursor().GetAround()
		}
	}

	return &dto.HistoryMessageInputDTO{
		Fields:                      mhr.GetFields(),
		IDs:                         ids,
		ThreadIDs:                   threadIDs,
		SenderIDs:                   senderIDs,
		Size:                        int(mhr.GetSize()),
		Types:                       types,
		Cursor:                      cursor,
		DomainID:                    int(mhr.GetDomainId()),
		CallerID:                    utils.IDsParser(mhr.GetCallerId()),
		SystemCall:                  mhr.GetSystemCall(),
		ConversationID:              utils.IDsParser(mhr.GetConversationId()),
		SystemMessageAllowListTypes: systemMessageAllowListTypes(mhr.GetSystemMessageAllowList()),
	}
}

func MapSearchMessagesRequest2SearchMessagesInputDTO(mr *impb.SearchMessagesRequest) *dto.SearchMessagesInputDTO {
	var (
		senderIDs = utils.Map(mr.GetSenderIds(), utils.IDsParser)
		types     = utils.Map(mr.GetTypes(), func(i int32) int { return int(i) })
		threadIDs uuid.UUIDs
		cursor    *dto.HistoryMessageCursor
	)

	if id := utils.IDsParser(mr.GetThreadId()); id != uuid.Nil {
		threadIDs = uuid.UUIDs{id}
	}

	if mr.GetCursor() != nil {
		cursor = new(dto.HistoryMessageCursor)
		{
			id, _ := uuid.Parse(mr.GetCursor().GetId())
			cursor.ID = id
			cursor.Direction = mr.GetCursor().GetBefore()
			cursor.Around = mr.GetCursor().GetAround()
		}
	}

	return &dto.SearchMessagesInputDTO{
		DomainID:                    int(mr.GetDomainId()),
		Fields:                      mr.GetFields(),
		Term:                        mr.GetQ(),
		ThreadIDs:                   threadIDs,
		SenderIDs:                   senderIDs,
		Types:                       types,
		Cursor:                      cursor,
		Size:                        int(mr.GetSize()),
		CallerID:                    utils.IDsParser(mr.GetCallerId()),
		SystemMessageAllowListTypes: systemMessageAllowListTypes(mr.GetSystemMessageAllowList()),
	}
}

func MapSearchLeftThreadsMessageHistoryRequest2LeftThreadsMessageHistoryInputDTO(mhr *impb.SearchLeftThreadsMessageHistoryRequest) *dto.LeftThreadsMessageHistoryInputDTO {
	var (
		threadID  uuid.UUID
		senderIDs = utils.Map(mhr.GetSenderIds(), utils.IDsParser)
		types     = utils.Map(mhr.GetTypes(), func(i int32) int { return int(i) })
		cursor    *dto.HistoryMessageCursor
	)

	threadID, _ = uuid.Parse(mhr.GetThreadId())

	if mhr.GetCursor() != nil {
		cursor = new(dto.HistoryMessageCursor)
		{
			id, _ := uuid.Parse(mhr.GetCursor().GetId())
			cursor.ID = id
			cursor.Direction = mhr.GetCursor().GetBefore()
			cursor.Around = mhr.GetCursor().GetAround()
		}
	}

	var periodFrom, periodTo time.Time
	if v := mhr.GetPeriodFrom(); v > 0 {
		periodFrom = time.UnixMilli(v)
	}

	if v := mhr.GetPeriodTo(); v > 0 {
		periodTo = time.UnixMilli(v)
	}

	return &dto.LeftThreadsMessageHistoryInputDTO{
		DomainID:                    int(mhr.GetDomainId()),
		Fields:                      mhr.GetFields(),
		ThreadID:                    threadID,
		SenderIDs:                   senderIDs,
		Types:                       types,
		PeriodFrom:                  periodFrom,
		PeriodTo:                    periodTo,
		Cursor:                      cursor,
		Size:                        int(mhr.GetSize()),
		SystemMessageAllowListTypes: systemMessageAllowListTypes(mhr.GetSystemMessageAllowList()),
	}
}

// systemMessageAllowListTypes converts a request's optional
// SystemMessageAllowList field into the plain []string the DTO/query_object
// layers use, preserving the 3-state presence semantics: an unset field (nil)
// maps to nil (not restricted); a present field maps to a non-nil slice —
// its own Types (allow-list) if non-empty, or a non-nil empty slice if empty
// (block all). GetTypes() on a nil-but-present message can itself return nil
// for an empty repeated field, which is why it's normalized here rather than
// passed straight through — losing non-nil-ness at this point would silently
// turn "block all system messages" into "not restricted".
func systemMessageAllowListTypes(allowList *impb.SystemMessageAllowList) []string {
	if allowList == nil {
		return nil
	}

	types := allowList.GetTypes()
	if types == nil {
		types = make([]string, 0)
	}

	return types
}

func MapMessage2SearchMessageHistoryResponse(messages []*model.Message, callerID uuid.UUID) *impb.SearchMessageHistoryResponse {
	responseMessages := utils.Map(messages, func(m *model.Message) *impb.HistoryMessage {
		return mapHistoryMessage(m, callerID)
	})

	return &impb.SearchMessageHistoryResponse{
		Items: responseMessages,
	}
}

func mapHistoryMessage(m *model.Message, callerID uuid.UUID) *impb.HistoryMessage {
	out := &impb.HistoryMessage{
		Id:        m.ID.String(),
		ThreadId:  m.ThreadID.String(),
		SenderId:  m.SenderID.String(),
		Type:      int32(m.Type),
		CreatedAt: max(m.CreatedAt.UnixMilli(), 0),
		UpdatedAt: max(m.UpdatedAt.UnixMilli(), 0),
		Seq:       m.Seq,
	}

	if m.ConversationID != nil {
		out.ConversationId = m.ConversationID.String()
	}

	if m.OriginThreadID != nil {
		out.OriginThreadId = m.OriginThreadID.String()
	}

	out.RevisionCount = m.RevisionCount

	if m.IsDeleted() {
		out.Deleted = true
		out.DeletedAt = m.DeletedAtUnixMillis()
		out.DeletedBy = mapThreadDialog2ThreadMember(m.DeletedBy)

		return out
	}

	md, err := structpb.NewStruct(m.Metadata)
	if err != nil {
		return nil
	}

	out.Body = m.Body
	out.Metadata = md
	out.Documents = mapDocs(m.Documents)
	out.Images = mapImages(m.Images)
	out.Location = mapLocation(m.Location)
	out.Contact = mapContact(m.Contact)
	out.System = mapSystem(m.System)
	out.Interactive = mapInteractive(m.Interactive)
	out.ReactedMetadata = mapReactedMetadata(m.ReactedMetadata)
	out.ReplyTo = mapReplyTo(m.ReplyTo)
	out.ForwardOrigin = mapForwardOrigin(m.ForwardOrigin)
	out.Reactions = mapReactions(m.Reactions, callerID)
	out.Failures = mapDeliveryFailures(m.Failures)

	return out
}

func mapDeliveryFailures(in []*model.DeliveryFailure) []*impb.DeliveryFailure {
	if len(in) == 0 {
		return nil
	}

	out := make([]*impb.DeliveryFailure, 0, len(in))
	for _, f := range in {
		out = append(out, &impb.DeliveryFailure{
			MemberId: f.MemberID.String(),
			// Rows written before failures were sanitized may still hold raw
			// provider codes and unredacted text; clients only know the
			// normalized codes.
			Error: &impb.DeliveryError{
				Code:    model.NormalizeDeliveryErrorCode(f.Code),
				Message: model.RedactSecrets(f.Message),
			},
		})
	}

	return out
}

func MapGetMessageRevisionsRequest2DTO(in *impb.GetMessageRevisionsRequest) *dto.GetMessageRevisionsRequest {
	return &dto.GetMessageRevisionsRequest{
		MessageID: utils.IDsParser(in.GetMessageId()),
		DomainID:  in.GetDomainId(),
		CallerID:  utils.IDsParser(in.GetCallerId()),
	}
}

func MapCheckFileAccessRequest2DTO(in *impb.CheckFileAccessRequest) *dto.CheckFileAccessRequest {
	return &dto.CheckFileAccessRequest{
		FileID:     in.GetFileId(),
		DomainID:   in.GetDomainId(),
		CallerID:   utils.IDsParser(in.GetCallerId()),
		SystemCall: in.GetSystemCall(),
	}
}

func MapFileAccess2CheckFileAccessResponse(in *model.FileAccess) *impb.CheckFileAccessResponse {
	return &impb.CheckFileAccessResponse{
		MessageId: in.MessageID.String(),
		ThreadId:  in.ThreadID.String(),
	}
}

func MapRevisions2GetMessageRevisionsResponse(entries []*model.MessageChangeEntry) *impb.GetMessageRevisionsResponse {
	return &impb.GetMessageRevisionsResponse{
		Items: utils.Map(entries, mapMessageChangeEntry),
	}
}

func mapMessageChangeEntry(in *model.MessageChangeEntry) *impb.MessageRevision {
	if in == nil {
		return nil
	}

	return &impb.MessageRevision{
		Version:   in.Version,
		Action:    impb.MessageRevisionAction(in.Action),
		Body:      in.Body,
		ChangedBy: mapThreadDialog2ThreadMember(in.ChangedBy),
		ChangedAt: in.ChangedAtUnixMillis(),
	}
}

func mapForwardOrigin(in *model.ForwardOrigin) *impb.ForwardOrigin {
	if in == nil {
		return nil
	}

	out := &impb.ForwardOrigin{
		Kind:           impb.ForwardOriginKind(in.Kind),
		SenderName:     in.SenderName,
		OriginalSentAt: in.OriginalSentAt,
	}

	if in.SenderID != nil {
		out.SenderId = in.SenderID.String()
	}

	if in.SourceMessageID != nil {
		out.SourceMessageId = in.SourceMessageID.String()
	}

	return out
}

func mapReactions(in []*model.MessageReaction, callerID uuid.UUID) []*impb.MessageReaction {
	return utils.Map(in, func(r *model.MessageReaction) *impb.MessageReaction {
		return &impb.MessageReaction{
			Reaction:      &impb.ReactionContent{Kind: &impb.ReactionContent_Emoji{Emoji: r.Emoji}},
			Count:         r.Count,
			ReactedByMe:   callerID != uuid.Nil && r.ReactedBy(callerID),
			ReactorIds:    utils.Map(r.ReactorIDs, uuid.UUID.String),
			LastReactedAt: r.LastReactedAt,
		}
	})
}

func mapReplyTo(in *model.ReplyToPreview) *impb.ReplyToMessage {
	if in == nil {
		return nil
	}

	out := &impb.ReplyToMessage{
		MessageId: in.MessageID.String(),
		SenderId:  in.SenderID.String(),
		Type:      in.Type.String(),
		Body:      in.Body,
		CreatedAt: in.CreatedAt,
		IsDeleted: in.IsDeleted,
	}

	if a := in.Attachment; a != nil {
		out.AttachmentKind = &a.Kind
		out.AttachmentName = a.Name
		out.AttachmentMime = a.Mime
		out.AttachmentAddress = a.Address
	}

	return out
}

func mapReactedMetadata(in *model.InteractiveCallback) *impb.InteractiveCallback {
	if in == nil {
		return nil
	}

	return &impb.InteractiveCallback{
		ReactedBy:    in.ReactedBy.String(),
		InReplyTo:    in.InReplyTo.String(),
		ButtonCode:   in.ButtonCode,
		CallbackData: in.CallbackData,
		ReactedAt:    in.ReactedAtUnix(),
	}
}

func mapLocation(location *model.MessageLocation) *impb.Location {
	if location == nil {
		return nil
	}

	return &impb.Location{
		Latitude:  location.Latitude,
		Longitude: location.Longitude,
		Name:      location.Name,
		Address:   location.Address,
	}
}

func mapInteractive(interactive *model.MessageInteractive) *impb.Interactive {
	if interactive == nil {
		return nil
	}

	protoInteractive := new(impb.Interactive)
	{
		protoInteractive.SingleUse = interactive.SingleUse
	}

	if interactive.Kind.ListReply != nil {
		protoInteractive.Kind = &impb.Interactive_ListReply{
			ListReply: mapInteractiveList(interactive.Kind.ListReply),
		}
	} else if interactive.Kind.Markup != nil {
		protoInteractive.Kind = &impb.Interactive_Markup{
			Markup: mapInteractiveMarkup(interactive.Kind.Markup),
		}
	}

	return protoInteractive
}

func mapInteractiveMarkup(interactiveMarkup *model.KeyboardButtonMarkup) *impb.KeyboardMarkup {
	if interactiveMarkup == nil {
		return nil
	}

	pbRows := make([]*impb.KeyboardRow, 0, len(interactiveMarkup.Rows))
	for _, row := range interactiveMarkup.Rows {
		if row == nil {
			continue
		}

		pbButtons := make([]*impb.KeyboardButton, 0, len(row.Buttons))
		for _, btn := range row.Buttons {
			if mappedBtn := mapButton(btn); mappedBtn != nil {
				pbButtons = append(pbButtons, mappedBtn)
			}
		}

		if len(pbButtons) > 0 {
			pbRows = append(pbRows, &impb.KeyboardRow{
				Buttons: pbButtons,
			})
		}
	}

	return &impb.KeyboardMarkup{
		Rows: pbRows,
	}
}

func mapInteractiveList(interactiveList *model.KeyboardListReply) *impb.KeyboardListReply {
	if interactiveList == nil {
		return nil
	}

	sections := make([]*impb.KeyboardRowWithSection, 0, len(interactiveList.Sections))
	for _, section := range interactiveList.Sections {
		mappedSection := mapListReplySection(section)
		if mappedSection != nil {
			sections = append(sections, mappedSection)
		}
	}

	return &impb.KeyboardListReply{
		MainButtonTitle: interactiveList.Title,
		Sections:        sections,
	}
}

func mapListReplySection(section *model.ListReplySection) *impb.KeyboardRowWithSection {
	if section == nil {
		return nil
	}

	buttons := make([]*impb.KeyboardButton, 0, len(section.Buttons))
	for _, btn := range section.Buttons {
		mappedBtn := mapButton(btn)
		if mappedBtn != nil {
			buttons = append(buttons, mappedBtn)
		}
	}

	return &impb.KeyboardRowWithSection{
		Section: section.Section,
		Buttons: buttons,
	}
}

func mapButton(button *model.KeyboardButton) *impb.KeyboardButton {
	if button == nil {
		return nil
	}

	buttonMetadata, _ := structpb.NewStruct(button.Metadata)

	pbButton := new(impb.KeyboardButton)
	{
		pbButton.Id = button.ID
		pbButton.Label = button.Label
		pbButton.Metadata = buttonMetadata
	}

	switch button.Type {
	case model.ActionTypeCallback:
		if button.Data != nil {
			pbButton.Kind = &impb.KeyboardButton_Callback{
				Callback: &impb.KeyboardButtonCallback{
					Data: *button.Data,
				},
			}
		}
	case model.ActionTypeURL:
		if button.URL != nil {
			pbButton.Kind = &impb.KeyboardButton_Url{
				Url: &impb.KeyboardButtonURL{
					Url: *button.URL,
				},
			}
		}
	case model.ActionTypeRequest:
		if button.Action != nil {
			pbButton.Kind = &impb.KeyboardButton_Request{
				Request: &impb.KeyboardButtonRequest{
					Action: *button.Action,
				},
			}
		}
	}

	return pbButton
}

func mapSystem(system *model.MessageSystem) *impb.System {
	if system == nil {
		return nil
	}

	pbMd, _ := structpb.NewStruct(system.Metadata)

	return &impb.System{
		Type:      system.Type,
		Metadata:  pbMd,
		MessageId: system.MessageID,
	}
}

func mapContact(contact *model.MessageContact) *impb.Contact {
	if contact == nil {
		return nil
	}

	return &impb.Contact{
		Name:        contact.Name,
		Email:       contact.Email,
		PhoneNumber: contact.PhoneNumber,
	}
}

func GetUniqueFrom(messages []*model.Message) []*impb.ThreadMember {
	members := set.New[model.ThreadDialog](0)

	for _, message := range messages {
		if mem := message.Member; mem != nil {
			members.Insert(*mem)
		}
	}

	return utils.Map(members.Slice(), func(p model.ThreadDialog) *impb.ThreadMember {
		return mapThreadDialog2ThreadMember(&p)
	})
}

func mapThreadDialog2ThreadMember(dialog *model.ThreadDialog) *impb.ThreadMember {
	if dialog == nil {
		return nil
	}

	out := &impb.ThreadMember{
		ContactId: dialog.ContactID.String(),
		Role:      new(ThreadOutConverter).ConvertThreadRole(dialog.ThreadRole),
	}

	if dialog.ID != uuid.Nil {
		out.Id = dialog.ID.String()
	}

	return out
}

func mapDocs(docs []*model.MessageDocument) []*impb.Document {
	return utils.Map(docs, func(md *model.MessageDocument) *impb.Document {
		return &impb.Document{
			Id:        md.ID.String(),
			MessageId: md.MessageID.String(),
			FileId:    md.FileID,
			Name:      md.Name,
			Mime:      md.Mime,
			Size:      md.Size,
			CreatedAt: md.CreatedAt.UnixMilli(),
			Url:       md.URL,
		}
	})
}

func mapImages(images []*model.MessageImage) []*impb.Image {
	return utils.Map(images, func(mi *model.MessageImage) *impb.Image {
		return &impb.Image{
			Id:        mi.ID.String(),
			MessageId: mi.MessageID.String(),
			FileId:    mi.FileID,
			Mime:      mi.Mime,
			Width:     mi.Width,
			Height:    mi.Height,
			CreatedAt: mi.CreatedAt.UnixMilli(),
			Url:       mi.URL,
		}
	})
}
