package queryobject

// Tables & View names
const (
	MessageHistoryView  string = "im_thread.v_messages"
	DirectSettingsTable string = "im_thread.direct_settings"
	ThreadTable         string = "im_thread.thread"
	ThreadDialogTable   string = "im_thread.thread_dialog"
	ThreadVariables     string = "im_thread.thread_variables"
	ThreadTagTable      string = "im_thread.thread_tag"
	ThreadPreviewTable  string = "im_thread.thread_preview"
	SourceRefTable      string = "im_thread.source_ref"
	QueueRefTable       string = "im_thread.queue_ref"
	ContactTable        string = "im_contact.contact"
	MessageErrorsTable  string = "im_message.message_errors"
	MessageRetriesTable string = "im_message.message_retries"
	ThreadMergeTable    string = "im_thread.thread_merge"
)

// Default values
const (
	DefaultLimit     int    = 20
	DefaultSortField string = "created_at"
)
