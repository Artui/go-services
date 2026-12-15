CREATE TABLE IF NOT EXISTS aguistore_threads (
	user_id TEXT NOT NULL,
	thread_id TEXT NOT NULL,
	title TEXT NOT NULL,
	preview TEXT NOT NULL,
	messages TEXT NOT NULL,
	updated_at BIGINT NOT NULL,
	PRIMARY KEY (user_id, thread_id)
);
CREATE TABLE IF NOT EXISTS aguistore_runs (
	user_id TEXT NOT NULL,
	thread_id TEXT NOT NULL,
	run_id TEXT NOT NULL,
	status TEXT NOT NULL,
	reason TEXT NOT NULL,
	interrupts TEXT NOT NULL,
	last_read_at BIGINT,
	PRIMARY KEY (user_id, thread_id)
);
CREATE TABLE IF NOT EXISTS aguistore_logs (
	user_id TEXT NOT NULL,
	thread_id TEXT NOT NULL,
	run_id TEXT NOT NULL,
	status TEXT NOT NULL,
	reason TEXT NOT NULL,
	last_seq BIGINT NOT NULL,
	PRIMARY KEY (user_id, thread_id)
);
CREATE TABLE IF NOT EXISTS aguistore_log_events (
	user_id TEXT NOT NULL,
	thread_id TEXT NOT NULL,
	seq BIGINT NOT NULL,
	event TEXT NOT NULL,
	PRIMARY KEY (user_id, thread_id, seq)
);
CREATE TABLE IF NOT EXISTS aguistore_attachments (
	user_id TEXT NOT NULL,
	attachment_id TEXT NOT NULL,
	name TEXT NOT NULL,
	mime TEXT NOT NULL,
	size BIGINT NOT NULL,
	data BLOB NOT NULL,
	created_at BIGINT NOT NULL,
	PRIMARY KEY (user_id, attachment_id)
)
