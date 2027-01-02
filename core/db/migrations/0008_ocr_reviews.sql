-- SPDX-License-Identifier: AGPL-3.0-or-later

-- New archives opt in. Existing archives keep their saved or implicit policy.
INSERT OR IGNORE INTO settings(key, value_json, updated_at)
SELECT 'llm.suggestions_enabled', 'false', unixepoch()
WHERE NOT EXISTS (SELECT 1 FROM users);

-- Browse is a document layout, not a permission.
UPDATE users SET capabilities = (
    SELECT json_group_array(value) FROM json_each(users.capabilities)
    WHERE value <> 'browse_folders'
)
WHERE EXISTS (SELECT 1 FROM json_each(users.capabilities) WHERE value = 'browse_folders');

-- Replacing a candidate assigns a new ID so an old review cannot accept it.
CREATE TABLE ocr_reviews (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    document_id  INTEGER NOT NULL UNIQUE REFERENCES documents(id) ON DELETE CASCADE,
    content      TEXT NOT NULL
) STRICT;

CREATE TRIGGER documents_invalidate_ocr_review
AFTER UPDATE OF content, original_blob ON documents
WHEN OLD.content IS NOT NEW.content OR OLD.original_blob IS NOT NEW.original_blob
BEGIN
    DELETE FROM ocr_reviews WHERE document_id = OLD.id;
END;
