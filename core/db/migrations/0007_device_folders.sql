-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Folders a paired Companion imports from, reported by the app so the web app
-- can list them beside the server's watched folder. Rows belong to the pairing
-- token: deleting the token removes them, and readers ignore revoked tokens.
CREATE TABLE device_folders (
    token_id      INTEGER NOT NULL REFERENCES api_tokens(id) ON DELETE CASCADE,
    folder_id     TEXT NOT NULL,
    name          TEXT NOT NULL,
    last_scan_at  INTEGER,
    updated_at    INTEGER NOT NULL,
    PRIMARY KEY (token_id, folder_id)
) STRICT;

-- The dispatcher checks the filing system at claim time, not at upload.
ALTER TABLE jd_systems ADD COLUMN processing_paused INTEGER NOT NULL DEFAULT 0 CHECK (processing_paused IN (0, 1));
