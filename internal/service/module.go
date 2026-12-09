package service

import (
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/fx"

	"github.com/webitel/im-thread-service/config"
	storageclient "github.com/webitel/im-thread-service/infra/webitel/storage"
	"github.com/webitel/im-thread-service/internal/adapter/journal"
	"github.com/webitel/im-thread-service/internal/adapter/pubsub"
	"github.com/webitel/im-thread-service/internal/service/decorators"
)

var Module = fx.Module(
	"service",

	fx.Provide(
		func(cfg *config.Config) ReactionCapabilities {
			return NewStaticReactionCapabilities(cfg.Reactions.AllowedEmoji)
		},
		fx.Annotate(newBaseRPCProvidersAdapter, fx.As(new(ProvidersAdapter))),
		NewMessageService,
		fx.Annotate(
			NewCloseCommand,
			fx.As(new(Command)),
			fx.ResultTags(`group:"commands"`),
		),
		fx.Annotate(
			NewCommandDispatcher,
			fx.ParamTags(`group:"commands"`),
		),
		NewMessageStatusService,
		NewReferenceCache,
		NewThreadService,
		NewThreadPermissionService,
		NewThreadTagService,
		func(s *ThreadTagService) ThreadTagHooks { return s },
		NewThreadPreviewService,
		NewMessageHistory,
		NewMediaProcessor,
		NewConversation,
		fx.Annotate(NewDirectThreadCreatorGuard, fx.As(new(DirectThreadCreatorGuarder))),
		fx.Annotate(
			NewDirectThreadCreator,
			fx.As(new(ThreadCreator)),
			fx.ResultTags(`group:"thread_creators"`),
		),

		fx.Annotate(
			NewThreadCreatorsFactory,
			fx.As(new(ThreadCreatorsFactoryProvider)),
			fx.ParamTags(`group:"thread_creators"`),
		),

		func(base *MessageHistoryService, storageServiceClient *storageclient.Client) *decorators.MessageHistoryEnricher {
			return decorators.NewMessageHistoryEnricher(base, storageServiceClient)
		},
		pubsub.NewOutboxSubscriberFactory,
		pubsub.NewRabbitPublisher,
		func(p *pgxpool.Pool) journal.DB { return p },
		func(db journal.DB, cfg *config.Config) *journal.Journal {
			return journal.New(db, journal.WithTTL(cfg.Journal.RetentionTTL))
		},
		NewThreadVariables,
		NewContactIdentificationService,
	),

	fx.Invoke(
		pubsub.RegisterOutboxForwarder,
		// Background identification work ends before the pool closes.
		func(lc fx.Lifecycle, s *ContactIdentificationService) {
			lc.Append(fx.Hook{OnStop: s.Shutdown})
		},
	),
)
