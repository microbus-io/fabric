-- DRIVER: mysql mariadb
CREATE TABLE chat_messages (
	id BIGINT NOT NULL AUTO_INCREMENT,
	room VARCHAR(64) NOT NULL,
	user_name VARCHAR(64) NOT NULL,
	message_text VARCHAR(1024) NOT NULL,
	sent_at DATETIME(3) NOT NULL,

	CONSTRAINT chat_messages_pk PRIMARY KEY (id),
	INDEX chat_messages_idx_room (room, id)
);

-- DRIVER: pgx cockroachdb
CREATE TABLE chat_messages (
	id BIGSERIAL,
	room VARCHAR(64) NOT NULL,
	user_name VARCHAR(64) NOT NULL,
	message_text VARCHAR(1024) NOT NULL,
	sent_at TIMESTAMP(3) NOT NULL,

	CONSTRAINT chat_messages_pk PRIMARY KEY (id)
);
-- DRIVER: pgx cockroachdb
CREATE INDEX chat_messages_idx_room ON chat_messages (room, id);

-- DRIVER: mssql
CREATE TABLE chat_messages (
	id BIGINT IDENTITY(1, 1),
	room NVARCHAR(64) NOT NULL,
	user_name NVARCHAR(64) NOT NULL,
	message_text NVARCHAR(1024) NOT NULL,
	sent_at DATETIME2(3) NOT NULL,

	CONSTRAINT chat_messages_pk PRIMARY KEY (id),
	INDEX chat_messages_idx_room (room, id)
);

-- DRIVER: sqlite
CREATE TABLE chat_messages (
	id INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
	room TEXT NOT NULL,
	user_name TEXT NOT NULL,
	message_text TEXT NOT NULL,
	sent_at DATETIME NOT NULL
);
-- DRIVER: sqlite
CREATE INDEX chat_messages_idx_room ON chat_messages (room, id);
