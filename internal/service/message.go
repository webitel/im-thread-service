package service

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/config"
	contactv1 "github.com/webitel/im-thread-service/gen/go/contact/v1"
	imcontact "github.com/webitel/im-thread-service/infra/webitel/im-contact"
	"github.com/webitel/im-thread-service/internal/domain/event"
	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/domain/shared"
	"github.com/webitel/im-thread-service/internal/service/dto"
	"github.com/webitel/im-thread-service/internal/service/guards"
	"github.com/webitel/im-thread-service/internal/store"
)

// ThreadTagHooks keeps the members' thread tags in step with messages and membership.
type ThreadTagHooks interface {
	OnMessage(ctx context.Context, uow store.UnitOfWork, msg *model.Message) error
	OnMemberLeft(ctx context.Context, uow store.UnitOfWork, threadID, contactID uuid.UUID) error
}

type ThreadManager interface {
	EnsureDirectThread(ctx context.Context, req *dto.EnsureDirectThreadRequest) (*model.Thread, error)
}

// ContactDirectory is the slice of the contact service MessageService needs.
type ContactDirectory interface {
	GetIdentity(ctx context.Context, contactID uuid.UUID, domainID int) (*imcontact.Identity, error)
	SearchContact(ctx context.Context, req *contactv1.SearchContactRequest) (*contactv1.ContactList, error)
}

type MessageService struct {
	uow              store.UnitOfWork
	logger           *slog.Logger
	threader         ThreadManager
	contactClient    ContactDirectory
	mediaProcessor   MediaProcessor
	providersAdapter ProvidersAdapter

	// Ephemeral typing-indicator collaborators (see typing.go).
	typingBus   TypingBus
	rateLimiter RateLimiter
	typingCfg   config.TypingConfig

	commands *CommandDispatcher
	tagHooks ThreadTagHooks
}

func NewMessageService(
	uow store.UnitOfWork,
	logger *slog.Logger,
	threader ThreadManager,
	contactClient *imcontact.Client,
	mediaProcessor MediaProcessor,
	providersAdapter ProvidersAdapter,
	typingBus TypingBus,
	rateLimiter RateLimiter,
	typingCfg config.TypingConfig,
	commands *CommandDispatcher,
	tagHooks ThreadTagHooks,
) *MessageService {
	return &MessageService{
		uow:              uow,
		logger:           logger,
		threader:         threader,
		contactClient:    contactClient,
		mediaProcessor:   mediaProcessor,
		providersAdapter: providersAdapter,
		typingBus:        typingBus,
		rateLimiter:      rateLimiter,
		typingCfg:        typingCfg,
		commands:         commands,
		tagHooks:         tagHooks,
	}
}

func (s *MessageService) sendMessageToExternalProvider(ctx context.Context, message *model.Message) error {
	return s.providersAdapter.SendMessage(ctx, message)
}

func (s *MessageService) seedThreadVariables(ctx context.Context, uow store.UnitOfWork, msg *model.Message, variables map[string]string) {
	if len(variables) == 0 || msg == nil || msg.Member == nil || msg.Member.ID == uuid.Nil {
		return
	}

	setBy := msg.Member.ID
	entries := make(map[string]model.VariableEntry, len(variables))

	for key, value := range variables {
		entries[key] = model.VariableEntry{Value: value, SetBy: setBy}
	}

	if _, err := uow.ThreadVariables().Set(ctx, &model.SetThreadVariablesCommand{
		Member: setBy,
		Variables: &model.ThreadVariables{
			ThreadID:  msg.ThreadID,
			Variables: entries,
		},
	}); err != nil {
		s.logger.WarnContext(ctx, "failed to seed thread variables from inbound message",
			"thread_id", msg.ThreadID,
			"member_id", setBy,
			"err", err,
		)
	}
}

func (s *MessageService) SendText(ctx context.Context, in *dto.SendTextRequest) (*dto.SendTextResponse, error) {
	if err := guards.SendTextGuard(in); err != nil {
		return nil, errors.InvalidArgument("validating text message", errors.WithCause(err), errors.WithID("service.message.send_text"))
	}

	log := s.logger.With("operation", "message.SendText")

	retry, err := s.planRetry(ctx, in.RetryOf, in.From, int32(in.DomainID))
	if err != nil {
		logSendError(ctx, log, "retry_of rejected", err)

		return nil, err
	}

	if retry.replay() {
		return &dto.SendTextResponse{ID: retry.replayID, To: in.To}, nil
	}

	{
		toVia := "<nil>"
		if via := in.To.ResolveVia(); via != nil {
			toVia = *via
		}

		log.Debug("incoming request",
			slog.String("to_id", in.To.ID.String()),
			slog.String("to_via", toVia),
		)
	}

	thread, err := s.threader.EnsureDirectThread(ctx, &dto.EnsureDirectThreadRequest{
		From:     &in.From,
		To:       &in.To,
		DomainID: int(in.DomainID),
		SendAs:   in.SendAs,
	})
	if err != nil {
		log.Error(
			"failed to ensure direct thread", "err", err,
			slog.Any("from", in.From),
			slog.Any("to", in.To),
			slog.Any("domain_id", in.DomainID),
			slog.String("member_id", in.From.ID.String()),
		)

		return nil, err
	}

	if err = retry.checkThread(thread.ID); err != nil {
		logSendError(ctx, log, "retry_of rejected", err)

		return nil, err
	}

	for i, m := range thread.Members {
		via := "<nil>"
		if m.Via != nil {
			via = *m.Via
		}

		log.Debug("thread member after EnsureDirectThread",
			slog.Int("index", i),
			slog.String("contact_id", m.ContactID.String()),
			slog.String("via", via),
		)
	}

	// A retry re-sends a stored text that failed to deliver; it is not fresh
	// input, so a body that looks like a command must not run it again.
	if retry == nil {
		if cmd, req, ok := s.commands.Match(thread, in); ok {
			return s.runCommand(ctx, in, cmd, req)
		}
	}

	replyPreview, err := s.resolveReply(ctx, in.ReplyToMessageID, in.ReplyToExternalID, &in.From, thread, int32(in.DomainID))
	if err != nil {
		return nil, err
	}

	msg := &model.Message{
		ThreadID:              thread.ID,
		DomainID:              int32(in.DomainID),
		From:                  in.From,
		Body:                  in.Body,
		To:                    thread.Members,
		Type:                  model.MessageTypeText,
		Metadata:              model.BuildMetadata(in.Body, in.Entities),
		SendAs:                in.SendAs,
		BotControllerMemberID: thread.BotControllerID,
		ReplyTo:               replyPreview,
		ForwardOrigin:         in.ForwardOrigin,
	}

	msg.SetMemberFromSlice(thread.Members)

	err = s.uow.WithinTransaction(ctx, func(ctx context.Context, uow store.UnitOfWork) error {
		saved, err := saveInConversation(ctx, uow, msg, uow.Messages().SaveMessage, retry.conversation())
		if err != nil {
			return err
		}

		saved.To = thread.Members
		saved.ReplyTo = msg.ReplyTo

		if err = s.recordInboundExternalID(ctx, uow, saved, &in.From, in.ExternalID); err != nil {
			return err
		}

		s.seedThreadVariables(ctx, uow, saved, in.Variables)

		if err = s.insertSentStatuses(ctx, uow, saved); err != nil {
			return err
		}

		saved.WithCreatedEvent(ctx, in.SendID)

		if err = s.dispatchMessageEvents(ctx, uow, saved); err != nil {
			return err
		}

		if err = s.replaceRetried(ctx, uow, retry, saved); err != nil {
			return err
		}

		msg = saved

		return nil
	})
	if err != nil {
		if replayID, ok := s.replayAfterRace(ctx, retry, err, int32(in.DomainID)); ok {
			return &dto.SendTextResponse{ID: replayID, To: in.To}, nil
		}

		logSendError(ctx, log, "error saving text message", err,
			slog.String("thread_id", thread.ID.String()),
			slog.String("from", msg.From.ID.String()),
		)

		if errors.Code(err) == codes.InvalidArgument {
			return nil, err
		}

		return nil, errors.Internal("error saving text message", errors.WithCause(err), errors.WithID("service.message.send_text"))
	}

	if err = s.sendMessageToExternalProvider(ctx, msg); err != nil {
		log.Error("sending text message to external providers", "error", err)
	}

	return &dto.SendTextResponse{ID: msg.ID, To: in.To}, nil
}

// runCommand runs cmd and saves its system message in one transaction.
func (s *MessageService) runCommand(ctx context.Context, in *dto.SendTextRequest, cmd Command, req CommandRequest) (*dto.SendTextResponse, error) {
	var (
		result *CommandResult
		saved  *model.Message
	)

	err := s.uow.WithinTransaction(ctx, func(txCtx context.Context, uow store.UnitOfWork) error {
		var e error
		if result, e = cmd.Execute(txCtx, uow, req); e != nil {
			return e
		}

		saved, e = s.saveSystemMessage(txCtx, uow, result.Message, result.Conversation)

		return e
	})
	if err != nil {
		s.logger.ErrorContext(ctx, "command failed", "err", err,
			slog.String("command", cmd.Name().String()),
			slog.String("thread_id", req.Thread.ID.String()))

		if code := errors.Code(err); code == codes.InvalidArgument || code == codes.NotFound {
			return nil, err
		}

		return nil, errors.Internal("error running command", errors.WithCause(err), errors.WithID("service.message.run_command"))
	}

	for _, notice := range result.Notices {
		if err = s.sendMessageToExternalProvider(ctx, notice); err != nil {
			s.logger.ErrorContext(ctx, "sending command notice to external providers", "error", err,
				slog.String("thread_id", notice.ThreadID.String()))
		}
	}

	return &dto.SendTextResponse{ID: saved.ID, To: in.To}, nil
}

func (s *MessageService) writeSystemMessage(ctx context.Context, msg *model.Message) (*model.Message, error) {
	var saved *model.Message

	err := s.uow.WithinTransaction(ctx, func(txCtx context.Context, uow store.UnitOfWork) error {
		var e error

		saved, e = s.saveSystemMessage(txCtx, uow, msg, nil)

		return e
	})
	if err != nil {
		return nil, err
	}

	return saved, nil
}

// saveSystemMessage runs in the caller's transaction; given is as in saveInConversation.
func (s *MessageService) saveSystemMessage(ctx context.Context, uow store.UnitOfWork, msg *model.Message, given *givenConversation) (*model.Message, error) {
	saved, err := saveInConversation(ctx, uow, msg, uow.Messages().SaveSystemMessage, given)
	if err != nil {
		return nil, err
	}

	saved.To = msg.To
	saved.IdempotencyKey = msg.IdempotencyKey

	if err = s.insertSentStatuses(ctx, uow, saved); err != nil {
		return nil, err
	}

	saved.WithCreatedEvent(ctx, msg.IdempotencyKey)

	if err = s.dispatchMessageEvents(ctx, uow, saved); err != nil {
		return nil, err
	}

	return saved, nil
}

func (s *MessageService) SendDocument(ctx context.Context, in *dto.SendDocumentRequest) (*dto.SendDocumentResponse, error) {
	log := s.logger.With("operation", "send_document")

	if err := in.Validate(); err != nil {
		log.Warn("send document request validation", "error", err)

		return nil, errors.InvalidArgument("send document request validation", errors.WithCause(err), errors.WithID("service.message.send_document"))
	}

	retry, err := s.planRetry(ctx, in.RetryOf, in.From, int32(in.DomainID))
	if err != nil {
		logSendError(ctx, log, "retry_of rejected", err)

		return nil, err
	}

	if retry.replay() {
		return &dto.SendDocumentResponse{ID: retry.replayID, To: in.To}, nil
	}

	t, err := s.threader.EnsureDirectThread(ctx, &dto.EnsureDirectThreadRequest{
		From:     &in.From,
		To:       &in.To,
		DomainID: int(in.DomainID),
		SendAs:   in.SendAs,
	})
	if err != nil {
		log.Error("resolving thread", "error", err, "from", in.From.ID.String(), "to", in.To.ID.String(), "to_type", in.To.Type.String())

		return nil, err
	}

	if err = retry.checkThread(t.ID); err != nil {
		logSendError(ctx, log, "retry_of rejected", err)

		return nil, err
	}

	replyPreview, err := s.resolveReply(ctx, in.ReplyToMessageID, in.ReplyToExternalID, &in.From, t, int32(in.DomainID))
	if err != nil {
		return nil, err
	}

	if err := s.assertDocumentsBelongToThread(ctx, t.ID, in.Document.Documents); err != nil {
		return nil, err
	}

	attachments := make([]AttachmentProcessor, len(in.Document.Documents))
	for i, doc := range in.Document.Documents {
		attachments[i] = doc
	}

	owner := fileOwner(in.From)

	if err := s.mediaProcessor.Process(ctx, in.DomainID, owner, attachments); err != nil {
		log.Error("processing input media", "error", err)

		return nil, err
	}

	filesMetadata, err := s.mediaProcessor.FetchFileLinksWithMetadata(ctx, in.DomainID, owner, attachments)
	if err != nil {
		return nil, errors.Wrap(err, errors.WithID("service.message.send_document"))
	}

	for i := range attachments {
		fileMetadata, ok := filesMetadata.FilesMetadata[attachments[i].GetID()]
		if !ok {
			continue
		}

		attachments[i].SetMime(fileMetadata.Mime)
		attachments[i].SetName(fileMetadata.Name)
		attachments[i].SetURL(fileMetadata.URL)
		attachments[i].SetSize(fileMetadata.Size)
	}

	msg := model.NewDocumentMessage(model.MessageCreate{
		ThreadID:   t.ID,
		DomainID:   int32(in.DomainID),
		From:       in.From,
		Recipients: t.Members,
		Body:       in.Document.Body,
		SendID:     in.SendID,
		Documents:  s.mapDocumentInputs(in.Document.Documents),
		Entities:   in.Entities,
	})
	msg.BotControllerMemberID = t.BotControllerID
	msg.SendAs = in.SendAs
	msg.ReplyTo = replyPreview
	msg.ForwardOrigin = in.ForwardOrigin
	msg.SetMemberFromSlice(t.Members)

	err = s.uow.WithinTransaction(ctx, func(txCtx context.Context, uow store.UnitOfWork) error {
		saved, err := saveInConversation(txCtx, uow, msg, uow.Messages().SaveMessage, retry.conversation())
		if err != nil {
			return errors.Internal("save message", errors.WithCause(err), errors.WithID("service.message.send_document"))
		}

		_, err = uow.Messages().SaveDocuments(txCtx, saved.ID, msg.Documents)
		if err != nil {
			return errors.Internal("save documents", errors.WithCause(err), errors.WithID("service.message.send_document"))
		}

		msg.ID = saved.ID
		msg.From = saved.From
		msg.Seq = saved.Seq

		if err = s.recordInboundExternalID(txCtx, uow, msg, &in.From, in.ExternalID); err != nil {
			return errors.Internal("save external message id", errors.WithCause(err), errors.WithID("service.message.send_document"))
		}

		s.seedThreadVariables(txCtx, uow, msg, in.Variables)

		if err := s.insertSentStatuses(txCtx, uow, msg); err != nil {
			return errors.Internal("insert sent statuses", errors.WithCause(err), errors.WithID("service.message.send_document"))
		}

		msg.WithCreatedEvent(ctx, in.SendID)

		if err := s.dispatchMessageEvents(txCtx, uow, msg); err != nil {
			return errors.Internal("dispatch message events", errors.WithCause(err), errors.WithID("service.message.send_document"))
		}

		return s.replaceRetried(txCtx, uow, retry, msg)
	})
	if err != nil {
		if replayID, ok := s.replayAfterRace(ctx, retry, err, int32(in.DomainID)); ok {
			return &dto.SendDocumentResponse{ID: replayID, To: in.To}, nil
		}

		logSendError(ctx, log, "send document failed", err)

		return nil, err
	}

	if err = s.sendMessageToExternalProvider(ctx, msg); err != nil {
		log.Error("sending document message to external providers", "error", err)
	}

	return &dto.SendDocumentResponse{ID: msg.ID, To: in.To}, nil
}

// Read marks the thread as read by the user up to the given message
// (inclusive): every earlier unread message of the recipient is covered by
// a single bulk update and a single status event.
func (s *MessageService) Read(ctx context.Context, in *dto.ReadMessageRequest) error {
	if err := guards.ValidateReadMessage(in); err != nil {
		return fmt.Errorf("validation: %w", err)
	}

	tID, _ := uuid.Parse(in.ThreadID)
	uID, _ := uuid.Parse(in.UserID)

	receipt := &model.ReadReceipt{DomainID: in.DomainID, ThreadID: tID, MemberID: uID, UpToSeq: in.UpToSeq}
	if in.UpToSeq == 0 {
		receipt.UpToMessageID, _ = uuid.Parse(in.MessageID)
	}

	return s.uow.WithinTransaction(ctx, func(txCtx context.Context, uow store.UnitOfWork) error {
		changes, err := uow.MessageStatuses().MarkRead(txCtx, []*model.ReadReceipt{receipt})
		if err != nil {
			return fmt.Errorf("read_message: %w", err)
		}

		// The horizon did not move: a member has already read that far, anyone else has nothing to read.
		if len(changes) == 0 {
			return checkUnmovedRead(txCtx, uow, receipt)
		}

		return dispatchStatusChangeEvents(txCtx, uow, changes)
	})
}

func checkUnmovedRead(ctx context.Context, uow store.UnitOfWork, receipt *model.ReadReceipt) error {
	members, err := uow.ThreadDialogStore().GetQuickView(ctx, &model.ThreadDialogStoreFilter{
		ThreadIDs:  []uuid.UUID{receipt.ThreadID},
		ContactIDs: []uuid.UUID{receipt.MemberID},
		DomainID:   int(receipt.DomainID),
	})
	if err != nil {
		return errors.Internal("checking thread membership", errors.WithCause(err), errors.WithID("service.message.read.membership"))
	}

	if len(members) == 0 {
		return errThreadNotReadable("service.message.read.not_allowed")
	}

	// MarkRead resolves the seq of a message id in place; zero means there is no such message.
	if receipt.UpToMessageID != uuid.Nil && receipt.UpToSeq == 0 {
		return errors.NotFound("message not found", errors.WithID("service.message.read.message_not_found"))
	}

	return nil
}

func (s *MessageService) UpdateMessageDelivery(ctx context.Context, in *model.MessageDelivery) error {
	log := s.logger.With("operation", "update_message_delivery")

	if in == nil {
		return errors.InvalidArgument("delivery report required", errors.WithID("service.message.update_message_delivery"))
	}

	if in.GateID == "" || in.ExternalID == "" {
		return errors.InvalidArgument("gate id and external message id are required", errors.WithID("service.message.update_message_delivery"))
	}

	if !in.Status.Valid() {
		return errors.InvalidArgument("unknown delivery status", errors.WithID("service.message.update_message_delivery"))
	}

	if in.At.IsZero() {
		in.At = time.Now().UTC()
	}

	rec, err := s.uow.MessageExternal().UpdateDelivery(ctx, in)
	if err != nil {
		if errors.Code(err) == codes.NotFound {
			log.WarnContext(ctx, "delivery report for an unknown message, ignoring",
				slog.String("gate_id", in.GateID),
				slog.String("external_id", in.ExternalID),
				slog.String("status", in.Status.String()),
			)

			return nil
		}

		return err
	}

	log.DebugContext(ctx, "delivery state recorded",
		slog.String("message_id", rec.MessageID.String()),
		slog.String("thread_id", rec.ThreadID.String()),
		slog.String("status", in.Status.String()),
	)

	return nil
}

func (s *MessageService) SendLocation(ctx context.Context, msg *model.Message) (*model.Message, error) {
	log := s.logger.With("operation", "send_location")

	retry, err := s.planRetry(ctx, msg.RetryOf, msg.From, msg.DomainID)
	if err != nil {
		logSendError(ctx, log, "retry_of rejected", err)

		return nil, err
	}

	if retry.replay() {
		return retry.replayedMessage(msg), nil
	}

	if err = s.prepareMessageForSending(ctx, msg); err != nil {
		log.ErrorContext(ctx, "prepare_message_failed", "err", err)

		return nil, err
	}

	if err = retry.checkThread(msg.ThreadID); err != nil {
		logSendError(ctx, log, "retry_of rejected", err)

		return nil, err
	}

	var savedMsg *model.Message

	err = s.uow.WithinTransaction(ctx, func(txCtx context.Context, uow store.UnitOfWork) error {
		var err error
		if savedMsg, err = saveInConversation(txCtx, uow, msg, uow.Messages().SaveMessageLocation, retry.conversation()); err != nil {
			return err
		}

		msg.ID = savedMsg.ID

		savedMsg.To = msg.To
		savedMsg.IdempotencyKey = msg.IdempotencyKey
		savedMsg.ReplyTo = msg.ReplyTo

		if err = s.recordInboundExternalID(txCtx, uow, savedMsg, &msg.From, msg.ExternalID); err != nil {
			return err
		}

		if err = s.insertSentStatuses(txCtx, uow, savedMsg); err != nil {
			return err
		}

		savedMsg.WithCreatedEvent(ctx, msg.IdempotencyKey)

		if err = s.dispatchMessageEvents(txCtx, uow, savedMsg); err != nil {
			return err
		}

		return s.replaceRetried(txCtx, uow, retry, savedMsg)
	})
	if err != nil {
		if replayID, ok := s.replayAfterRace(ctx, retry, err, msg.DomainID); ok {
			retry.replayID = replayID

			return retry.replayedMessage(msg), nil
		}

		logSendError(ctx, log, "location_transaction_failed", err)

		return nil, err
	}

	// The message is saved: a channel rejection reaches the client as a
	// delivery failure on it (MarkFailed), not as an error of this call.
	if err = s.sendMessageToExternalProvider(ctx, msg); err != nil {
		log.Error("sending location message to external providers", "error", err)
	}

	return savedMsg, nil
}

func (s *MessageService) SendContact(ctx context.Context, msg *model.Message) (*model.Message, error) {
	log := s.logger.With("operation", "send_contact")

	retry, err := s.planRetry(ctx, msg.RetryOf, msg.From, msg.DomainID)
	if err != nil {
		logSendError(ctx, log, "retry_of rejected", err)

		return nil, err
	}

	if retry.replay() {
		return retry.replayedMessage(msg), nil
	}

	if err = s.prepareMessageForSending(ctx, msg); err != nil {
		log.ErrorContext(ctx, "prepare_message_failed", "err", err)

		return nil, err
	}

	if err = retry.checkThread(msg.ThreadID); err != nil {
		logSendError(ctx, log, "retry_of rejected", err)

		return nil, err
	}

	var savedMsg *model.Message

	err = s.uow.WithinTransaction(ctx, func(txCtx context.Context, uow store.UnitOfWork) error {
		var err error
		if savedMsg, err = saveInConversation(txCtx, uow, msg, uow.Messages().SaveMessageContact, retry.conversation()); err != nil {
			return err
		}

		msg.ID = savedMsg.ID

		savedMsg.To = msg.To
		savedMsg.IdempotencyKey = msg.IdempotencyKey
		savedMsg.ReplyTo = msg.ReplyTo

		if err = s.recordInboundExternalID(txCtx, uow, savedMsg, &msg.From, msg.ExternalID); err != nil {
			return err
		}

		if err = s.insertSentStatuses(txCtx, uow, savedMsg); err != nil {
			return err
		}

		savedMsg.WithCreatedEvent(ctx, msg.IdempotencyKey)

		if err = s.dispatchMessageEvents(txCtx, uow, savedMsg); err != nil {
			return err
		}

		return s.replaceRetried(txCtx, uow, retry, savedMsg)
	})
	if err != nil {
		if replayID, ok := s.replayAfterRace(ctx, retry, err, msg.DomainID); ok {
			retry.replayID = replayID

			return retry.replayedMessage(msg), nil
		}

		logSendError(ctx, log, "contact_transaction_failed", err)

		return nil, err
	}

	// The message is saved: a channel rejection reaches the client as a
	// delivery failure on it (MarkFailed), not as an error of this call.
	if err = s.sendMessageToExternalProvider(ctx, msg); err != nil {
		log.Error("sending contact message to external providers", "error", err)
	}

	return savedMsg, nil
}

func (s *MessageService) SendInteractive(ctx context.Context, msg *model.Message) (*model.Message, error) {
	log := s.logger.With("operation", "send_interactive")

	if err := validateAttachmentURLs(msg); err != nil {
		log.WarnContext(ctx, "attachment url rejected", "err", err)

		return nil, err
	}

	if err := s.prepareMessageForSending(ctx, msg); err != nil {
		log.ErrorContext(ctx, "prepare_message_failed", "err", err)

		return nil, err
	}

	if len(msg.Documents) > 0 || len(msg.Images) > 0 {
		attachments := make([]AttachmentProcessor, 0, len(msg.Documents)+len(msg.Images))
		for _, doc := range msg.Documents {
			attachments = append(attachments, doc)
		}

		for _, img := range msg.Images {
			attachments = append(attachments, img)
		}

		if err := s.mediaProcessor.Process(ctx, int64(msg.DomainID), "", attachments); err != nil {
			log.ErrorContext(ctx, "media_process_failed", "err", err)

			return nil, errors.Wrap(err, errors.WithID("service.message.save_interactive.media_process_failed"))
		}
	}

	var savedMsg *model.Message

	err := s.uow.WithinTransaction(ctx, func(ctx context.Context, uow store.UnitOfWork) error {
		var err error
		if savedMsg, err = saveInConversation(ctx, uow, msg, uow.Messages().SaveInteractiveMessage, nil); err != nil {
			return err
		}

		msg.ID = savedMsg.ID

		savedMsg.To = msg.To

		if err = s.insertSentStatuses(ctx, uow, savedMsg); err != nil {
			return err
		}

		savedMsg.WithCreatedEvent(ctx, msg.IdempotencyKey)

		return s.dispatchMessageEvents(ctx, uow, savedMsg)
	})
	if err != nil {
		log.ErrorContext(ctx, "transaction failed", "err", err)

		return nil, err
	}

	if err = s.sendMessageToExternalProvider(ctx, msg); err != nil {
		log.Error("sending interactive message to external providers", "error", err)
	}

	return savedMsg, nil
}

func validateAttachmentURLs(msg *model.Message) error {
	for _, doc := range msg.Documents {
		if doc.URL == "" {
			continue
		}

		if err := dto.ValidateFileURL(doc.URL); err != nil {
			return err
		}
	}

	for _, img := range msg.Images {
		if img.URL == "" {
			continue
		}

		if err := dto.ValidateFileURL(img.URL); err != nil {
			return err
		}
	}

	return nil
}

func (s *MessageService) SendInteractiveCallback(ctx context.Context, callback *model.InteractiveCallback) (*model.InteractiveCallback, error) {
	log := s.logger.With("operation", "send_interactive_callback")

	var savedCallback *model.InteractiveCallback

	err := s.uow.WithinTransaction(ctx, func(ctx context.Context, uow store.UnitOfWork) error {
		var err error
		if savedCallback, err = uow.InteractiveCallback().Save(ctx, callback); err != nil {
			return err
		}

		savedCallback.WithCreatedEvent(ctx)

		return s.dispatchInteractiveCallbackEvents(ctx, uow, savedCallback)
	})
	if err != nil {
		log.ErrorContext(
			ctx,
			"save_failed",
			"err", err,
			"reacted_by", callback.ReactedBy,
			"in_reply_to", callback.InReplyTo,
			"button_code", callback.ButtonCode,
		)

		return nil, err
	}

	return savedCallback, nil
}

func (s *MessageService) SendSystemMessage(ctx context.Context, msg *model.Message) (*model.Message, error) {
	log := s.logger.With("operation", "send_system_message")

	if err := s.prepareMessageForSending(ctx, msg); err != nil {
		log.ErrorContext(ctx, "prepare_message_failed", "err", err)

		return nil, err
	}

	savedMsg, err := s.writeSystemMessage(ctx, msg)
	if err != nil {
		log.ErrorContext(ctx, "transaction_failed", "err", err)

		return nil, err
	}

	// A service event is as much a part of the conversation as a reply is, so
	// the external channel has to hear about it too — that is what makes the
	// per-gate templates reach a customer at all.
	if err = s.sendMessageToExternalProvider(ctx, savedMsg); err != nil {
		log.Error("sending system message to external providers", "error", err)
	}

	return savedMsg, nil
}

func (s *MessageService) EditMessage(ctx context.Context, msg *model.Message) (*model.Message, error) {
	log := s.logger.With("operation", "edit_message")

	if msg == nil || msg.ID == uuid.Nil {
		return nil, errors.InvalidArgument("message id is required", errors.WithID("service.message.edit_message"))
	}

	editor := msg.From
	if editor.ID == uuid.Nil {
		return nil, errors.InvalidArgument("editor identity is required", errors.WithID("service.message.edit_message"))
	}

	var editedMsg *model.Message

	err := s.uow.WithinTransaction(ctx, func(txCtx context.Context, uow store.UnitOfWork) error {
		var err error
		if editedMsg, err = uow.Messages().EditMessage(txCtx, msg); err != nil {
			return err
		}

		members, err := uow.ThreadDialogStore().GetQuickView(txCtx, &model.ThreadDialogStoreFilter{
			ThreadIDs:      []uuid.UUID{editedMsg.ThreadID},
			IncludeDeleted: false,
		})
		if err != nil {
			return err
		}

		editedMsg.To = members
		editedMsg.From = editor
		editedMsg.WithEditedEvent(txCtx)

		return s.dispatchMessageEvents(txCtx, uow, editedMsg)
	})
	if err != nil {
		log.ErrorContext(ctx, "transaction_failed", "err", err)

		return nil, err
	}

	return editedMsg, nil
}

// DeleteMessages soft-deletes the caller's own messages, provided the caller
// still holds can_delete_messages in that thread. It is best-effort: messages
// the caller may not remove come back as skipped, each with its reason, rather
// than failing the whole batch. Repeating the call is safe: a message an
// earlier attempt already deleted is neither deleted again nor re-announced, it
// is skipped as already_deleted. A batch that removed nothing and hit nothing
// already deleted is refused, and the error names the reasons.
func (s *MessageService) DeleteMessages(ctx context.Context, in *dto.DeleteMessagesRequest) (*dto.DeleteMessagesResponse, error) {
	log := s.logger.With("operation", "delete_messages")

	if in == nil || len(in.IDs) == 0 {
		return nil, errors.InvalidArgument("message ids are required", errors.WithID("service.message.delete_messages"))
	}

	deleter := in.DeletedBy
	if deleter.ID == uuid.Nil {
		return nil, errors.InvalidArgument("deleter identity is required", errors.WithID("service.message.delete_messages"))
	}

	deleterContact := s.resolveContactIdentity(ctx, deleter.ID, in.DomainID)

	var (
		deletedAt  time.Time
		deletedIDs = make(uuid.UUIDs, 0, len(in.IDs))
		skipped    []model.MessageSkip
	)

	err := s.uow.WithinTransaction(ctx, func(txCtx context.Context, uow store.UnitOfWork) error {
		outcome, err := uow.Messages().DeleteMessages(txCtx, in.IDs, deleter.ID)
		if err != nil {
			return err
		}

		skipped = outcome.Skipped

		if len(outcome.Deleted) == 0 && !alreadyDeletedSkip(outcome.Skipped) {
			return errors.Forbidden(
				"no messages could be deleted: "+skipReasonSummary(outcome.Skipped),
				errors.WithID("service.message.delete.not_allowed"),
			)
		}

		// A batch may span several threads, so resolve the recipient list once
		// per thread rather than once per message.
		membersByThread := make(map[uuid.UUID][]*model.ThreadDialog)

		// Each Publish row-locks its thread; lock threads in a fixed order so two
		// multi-thread batches cannot deadlock. Stable keeps per-thread order.
		slices.SortStableFunc(outcome.Deleted, func(a, b *model.Message) int {
			return bytes.Compare(a.ThreadID[:], b.ThreadID[:])
		})

		for _, msg := range outcome.Deleted {
			members, ok := membersByThread[msg.ThreadID]
			if !ok {
				if members, err = uow.ThreadDialogStore().GetQuickView(txCtx, &model.ThreadDialogStoreFilter{
					ThreadIDs:      []uuid.UUID{msg.ThreadID},
					IncludeDeleted: false,
				}); err != nil {
					return err
				}

				membersByThread[msg.ThreadID] = members
			}

			msg.To = members
			msg.From = deleter
			msg.WithDeletedEvent(txCtx, deleterContact)

			if err = s.dispatchMessageEvents(txCtx, uow, msg); err != nil {
				return err
			}

			deletedIDs = append(deletedIDs, msg.ID)

			if deletedAt.IsZero() {
				deletedAt = msg.DeletedAtOrNow()
			}
		}

		// A deleted message no longer counts as unread for anyone.
		// Sorted like the Publish locks above.
		threadIDs := slices.SortedFunc(maps.Keys(membersByThread), func(a, b uuid.UUID) int {
			return bytes.Compare(a[:], b[:])
		})

		return uow.MessageStatuses().RecountUnread(txCtx, threadIDs)
	})
	if err != nil {
		log.ErrorContext(ctx, "transaction_failed", "err", err)

		return nil, err
	}

	return &dto.DeleteMessagesResponse{
		DeletedIDs: deletedIDs,
		Skipped:    skipped,
		DeletedAt:  deletedAt,
	}, nil
}

// resolveContactIdentity fetches the contact behind an actor so the emitted
// event can carry it. It runs before the transaction opens: a nil result only
// costs consumers the enriched fields, never the delete itself.
func (s *MessageService) resolveContactIdentity(ctx context.Context, contactID uuid.UUID, domainID int32) *model.ContactIdentity {
	if contactID == uuid.Nil {
		return nil
	}

	identity, err := s.contactClient.GetIdentity(ctx, contactID, int(domainID))
	if err != nil {
		s.logger.WarnContext(ctx, "failed to resolve actor contact",
			slog.Any("contact_id", contactID),
			slog.Any("err", err),
		)

		return nil
	}

	if identity == nil {
		return nil
	}

	return &model.ContactIdentity{
		Sub:      identity.Sub,
		Issuer:   identity.Issuer,
		Type:     identity.Type,
		Name:     identity.Name,
		Username: identity.Username,
		IsBot:    identity.IsBot,
	}
}

func alreadyDeletedSkip(skipped []model.MessageSkip) bool {
	return slices.ContainsFunc(skipped, func(s model.MessageSkip) bool {
		return s.Reason == model.MessageSkipAlreadyDeleted
	})
}

func skipReasonSummary(skipped []model.MessageSkip) string {
	if len(skipped) == 0 {
		return model.MessageSkipNotFound.String()
	}

	if len(skipped) == 1 {
		return skipped[0].Reason.String()
	}

	var (
		counts = make(map[model.MessageSkipReason]int, len(skipped))
		order  = make([]model.MessageSkipReason, 0, len(skipped))
	)

	for _, s := range skipped {
		if _, ok := counts[s.Reason]; !ok {
			order = append(order, s.Reason)
		}

		counts[s.Reason]++
	}

	parts := make([]string, 0, len(order))
	for _, reason := range order {
		parts = append(parts, fmt.Sprintf("%s (%d)", reason, counts[reason]))
	}

	return strings.Join(parts, ", ")
}

// SetReaction sets, replaces or clears the caller's single emoji reaction on a
// message. It is idempotent per send_id: every at-least-once redelivery of the
// same request is a no-op (dedup ledger), so a retried toggle-off never
// resurrects a reaction and a reordered retry never reverts a newer state.
// Distinct requests apply in arrival order (last-writer-wins). A no-op change
// publishes nothing; a real change is fanned out to both sides via a
// MessageReaction event and forwarded best-effort to the external messenger
// (subject to the messenger's capabilities).
func (s *MessageService) SetReaction(ctx context.Context, in *dto.SetReactionRequest) (*dto.SetReactionResponse, error) {
	log := s.logger.With("operation", "set_reaction")

	if err := guards.ValidateSetReaction(in); err != nil {
		return nil, err
	}

	reaction := &model.Reaction{
		MessageID:      in.MessageID,
		DomainID:       in.DomainID,
		ReactorID:      in.Reactor.ID,
		Emoji:          in.Emoji,
		IdempotencyKey: in.IdempotencyKey,
		ExternalID:     in.ExternalID,
		Reactor:        in.Reactor,
	}

	if in.ThreadID != nil {
		reaction.ThreadID = *in.ThreadID
	}

	var result *model.ReactionResult

	err := s.uow.WithinTransaction(ctx, func(txCtx context.Context, uow store.UnitOfWork) error {
		var err error
		if result, err = uow.MessageReactions().SetReaction(txCtx, reaction); err != nil {
			if errors.Is(err, store.ErrReactionNotAllowed) {
				return errors.Forbidden(
					"reaction not allowed: message not found, deleted, or the reactor may not react in this thread",
					errors.WithID("service.message.set_reaction.not_allowed"),
				)
			}

			return err
		}

		if !result.Changed {
			return nil
		}

		reaction.ThreadID = result.ThreadID

		members, err := uow.ThreadDialogStore().GetQuickView(txCtx, &model.ThreadDialogStoreFilter{
			ThreadIDs:      []uuid.UUID{reaction.ThreadID},
			IncludeDeleted: false,
		})
		if err != nil {
			return err
		}

		reaction.To = members

		// Lock first so the aggregate read includes all earlier reactions.
		if err := uow.ThreadStore().LockForUpdate(txCtx, reaction.ThreadID); err != nil {
			return err
		}

		aggregate, err := uow.MessageReactions().AggregateForMessage(txCtx, reaction.MessageID)
		if err != nil {
			return err
		}

		reaction.WithReactionEvent(txCtx, result, aggregate)

		return s.dispatchReactionEvents(txCtx, uow, reaction)
	})
	if err != nil {
		log.ErrorContext(ctx, "transaction_failed", "err", err)

		return nil, err
	}

	if result.Changed {
		if err = s.providersAdapter.SendReaction(ctx, reaction, result); err != nil {
			log.Error("forwarding reaction to external providers", "error", err)
		}
	}

	return &dto.SetReactionResponse{
		Action:    result.Action,
		Emoji:     result.Emoji,
		ReactedAt: result.ReactedAt,
	}, nil
}

func (s *MessageService) prepareMessageForSending(ctx context.Context, msg *model.Message) error {
	t, err := s.threader.EnsureDirectThread(ctx, &dto.EnsureDirectThreadRequest{
		DomainID: int(msg.DomainID),
		From:     &msg.From,
		To:       &msg.SendTo,
		SendAs:   msg.SendAs,
	})
	if err != nil {
		return err
	}

	msg.ThreadID = t.ID
	msg.To = t.Members
	msg.BotControllerMemberID = t.BotControllerID

	msg.SetMemberFromSlice(t.Members)

	if msg.ReplyTo != nil {
		preview, err := s.resolveReplyPreview(ctx, msg.ReplyTo.MessageID, t.ID, msg.DomainID)
		if err != nil {
			return err
		}

		msg.ReplyTo = preview
	} else if msg.ReplyToExternalID != "" {
		msg.ReplyTo = s.resolveExternalReply(ctx, msg.ReplyToExternalID, &msg.From, t, msg.DomainID)
	}

	return nil
}

func (s *MessageService) resolveReply(
	ctx context.Context,
	replyToID *uuid.UUID,
	replyToExternalID string,
	from *shared.Peer,
	t *model.Thread,
	domainID int32,
) (*model.ReplyToPreview, error) {
	if replyToID != nil {
		return s.resolveReplyPreview(ctx, *replyToID, t.ID, domainID)
	}

	return s.resolveExternalReply(ctx, replyToExternalID, from, t, domainID), nil
}

func (s *MessageService) resolveExternalReply(
	ctx context.Context,
	replyToExternalID string,
	from *shared.Peer,
	t *model.Thread,
	domainID int32,
) *model.ReplyToPreview {
	if replyToExternalID == "" {
		return nil
	}

	gateID := gateIDForPeer(from, t.Members)
	if gateID == "" {
		return nil
	}

	log := s.logger.With("gate_id", gateID, "reply_to_external_id", replyToExternalID)

	id, err := s.uow.MessageExternal().LookupMessageID(ctx, gateID, replyToExternalID)
	if err != nil {
		log.WarnContext(ctx, "external reply lookup failed; saving message without reply link", "err", err)

		return nil
	}

	if id == uuid.Nil {
		log.WarnContext(ctx, "external reply reference not found; saving message without reply link")

		return nil
	}

	preview, err := s.uow.Messages().GetReplyPreview(ctx, id, domainID)
	if err != nil || preview.ThreadID != t.ID {
		log.WarnContext(ctx, "external reply target unusable; saving message without reply link", "err", err)

		return nil
	}

	return preview
}

func (s *MessageService) resolveReplyPreview(ctx context.Context, replyToID, threadID uuid.UUID, domainID int32) (*model.ReplyToPreview, error) {
	if replyToID == uuid.Nil {
		return nil, errors.InvalidArgument("reply_to_message_id is not a valid uuid", errors.WithID("service.message.reply_target"))
	}

	preview, err := s.uow.Messages().GetReplyPreview(ctx, replyToID, domainID)
	if err != nil {
		if errors.Is(err, store.ErrReplyTargetNotFound) {
			return nil, errors.InvalidArgument("reply target message not found in this thread", errors.WithID("service.message.reply_target"))
		}

		return nil, err
	}

	if preview.ThreadID != threadID {
		return nil, errors.InvalidArgument("reply target message not found in this thread", errors.WithID("service.message.reply_target"))
	}

	return preview, nil
}

func (s *MessageService) recordInboundExternalID(ctx context.Context, uow store.UnitOfWork, msg *model.Message, from *shared.Peer, externalID string) error {
	if externalID == "" {
		return nil
	}

	gateID := gateIDForPeer(from, msg.To)
	if gateID == "" {
		s.logger.WarnContext(ctx, "inbound message has external id but no gate; skipping mapping",
			"message_id", msg.ID.String(),
			"external_id", externalID,
		)

		return nil
	}

	return uow.MessageExternal().Save(ctx, &model.MessageExternalID{
		MessageID:  msg.ID,
		ThreadID:   msg.ThreadID,
		GateID:     gateID,
		ExternalID: externalID,
		Direction:  model.ExternalDirectionInbound,
	})
}

func gateIDForPeer(peer *shared.Peer, members []*model.ThreadDialog) string {
	if peer == nil {
		return ""
	}

	if via := peer.ResolveVia(); via != nil {
		return *via
	}

	for _, m := range members {
		if m != nil && m.ContactID == peer.ID && m.Via != nil && *m.Via != "" {
			return *m.Via
		}
	}

	return ""
}

// --- Internal Helpers ---

// statusViaBot is the confirmation source recorded for bot recipients.
const statusViaBot = "bot"

// insertSentStatuses creates per-recipient SENT status rows for a freshly
// saved message: every thread member except the effective sender. No status
// event is published — MessageCreated already implies the initial SENT state.
//
// Bot members are promoted to DELIVERED right away: the transactional
// outbox hand-off is the delivery into the bot pipeline, and bots publish
// no receipts of their own, so DELIVERED is their terminal state. The
// promotion does publish a status event so timelines update live.
func (s *MessageService) insertSentStatuses(ctx context.Context, uow store.UnitOfWork, msg *model.Message) error {
	var botReceipts []*model.StatusReceipt

	for _, member := range msg.Recipients() {
		if member.IsBot {
			botReceipts = append(botReceipts, &model.StatusReceipt{
				DomainID:  msg.DomainID,
				ThreadID:  msg.ThreadID,
				MessageID: msg.ID,
				MemberID:  member.ContactID,
				Via:       statusViaBot,
			})
		}
	}

	if err := uow.MessageStatuses().InsertSent(ctx, msg, msg.RecipientIDs()); err != nil {
		return err
	}

	if err := s.tagHooks.OnMessage(ctx, uow, msg); err != nil {
		return err
	}

	if len(botReceipts) == 0 {
		return nil
	}

	changes, err := uow.MessageStatuses().MarkDelivered(ctx, botReceipts)
	if err != nil {
		return fmt.Errorf("marking bot recipients delivered: %w", err)
	}

	return dispatchStatusChangeEvents(ctx, uow, changes)
}

func (s *MessageService) dispatchInteractiveCallbackEvents(ctx context.Context, uow store.UnitOfWork, callback *model.InteractiveCallback) error {
	evs := callback.Events()
	if len(evs) == 0 {
		s.logger.Warn("service.message.dispatchInteractiveCallbackEvents: no events to dispatch")

		return nil
	}

	return s.dispatchEvents(ctx, uow, evs, func(e event.Outboxer) string {
		return fmt.Sprintf("im_message.%s.interactive_callback.%s.%s",
			e.RecipientID(),
			e.EventType(),
			e.Version(),
		)
	})
}

func (s *MessageService) dispatchReactionEvents(ctx context.Context, uow store.UnitOfWork, reaction *model.Reaction) error {
	evs := reaction.Events()
	if len(evs) == 0 {
		return nil
	}

	return s.dispatchEvents(ctx, uow, evs, func(e event.Outboxer) string {
		return fmt.Sprintf("im_message.%s.message.reaction.%s",
			e.RecipientID(),
			e.Version(),
		)
	})
}

func (s *MessageService) dispatchMessageEvents(ctx context.Context, uow store.UnitOfWork, msg *model.Message) error {
	evs := msg.Events()
	if len(evs) == 0 {
		return errors.New("domain events queue is empty: transaction aborted")
	}

	return s.dispatchEvents(ctx, uow, evs, func(e event.Outboxer) string {
		return fmt.Sprintf("im_message.%s.message.%s.%s",
			e.RecipientID(),
			messageEventAction(e),
			e.Version(),
		)
	})
}

func messageEventAction(e event.Outboxer) string {
	switch e.EventType() {
	case event.MessageEditedEvent:
		return "edited"
	case event.MessageDeletedEvent:
		return "deleted"
	case event.MessageReactionEvent:
		return "reaction"
	default:
		return "created"
	}
}

func buildMessageCreatedTopic(recipientID uuid.UUID, version string) string {
	return fmt.Sprintf("im_message.%s.message.created.%s", recipientID, version)
}

func (s *MessageService) dispatchEvents(ctx context.Context, uow store.UnitOfWork, eventss []event.Outboxer, topicCallback func(event.Outboxer) string) error {
	for _, event := range eventss {
		topic := topicCallback(event)

		if err := uow.Outbox().Publish(ctx, topic, event); err != nil {
			return fmt.Errorf("outbox publish failed: %w", err)
		}
	}

	return nil
}

func (s *MessageService) assertDocumentsBelongToThread(ctx context.Context, threadID uuid.UUID, docs []*dto.Document) error {
	fileIDs := make([]int64, 0, len(docs))
	for _, doc := range docs {
		if doc != nil && doc.ID > 0 {
			fileIDs = append(fileIDs, doc.ID)
		}
	}

	if len(fileIDs) == 0 {
		return nil
	}

	foreign, err := s.uow.Messages().FileIDsBoundToOtherThreads(ctx, fileIDs, threadID)
	if err != nil {
		return errors.Internal("verify document ownership", errors.WithCause(err), errors.WithID("service.message.send_document.verify_documents"))
	}

	if len(foreign) > 0 {
		return errors.Forbidden(
			fmt.Sprintf("files %v were not uploaded in this chat", foreign),
			errors.WithID("service.message.send_document.foreign_documents"),
		)
	}

	return nil
}

func fileOwner(from shared.Peer) string {
	if from.Identity != nil && from.Identity.ViaInfo != nil && from.Identity.ViaInfo.ID != "" {
		return from.Identity.ViaInfo.ID
	}

	if from.Identity != nil && from.Identity.Issuer == shared.IssuerWebitel {
		return ""
	}

	return from.ID.String()
}

func (s *MessageService) mapDocumentInputs(dtoDocs []*dto.Document) []model.DocumentInput {
	inputs := make([]model.DocumentInput, 0, len(dtoDocs))
	for _, doc := range dtoDocs {
		inputs = append(inputs, model.DocumentInput{
			FileID:   strconv.FormatInt(doc.ID, 10),
			Name:     doc.Name,
			MimeType: doc.MimeType,
			Size:     doc.Size,
			URL:      doc.URL,
		})
	}

	return inputs
}
