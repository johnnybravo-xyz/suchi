// SPDX-License-Identifier: AGPL-3.0-or-later

package api

// postIngestPayload is what UploadDocument writes into the jobs.payload
// column when it enqueues a post-ingest job. Kept as a plain struct
// (not a shared package) because it is a value-type contract between
// the API and the post-ingest handler — small enough to duplicate at
// the handler side if we ever split modules.
type postIngestPayload struct {
	FirstImport bool `json:"first_import,omitempty"`

	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	MIME   string `json:"mime_type"`

	// Consumption-trigger context. Uploaders populate what they have;
	// missing fields disable the matching filter in automations.
	Filename   string `json:"filename,omitempty"`
	SourcePath string `json:"source_path,omitempty"`
	MailRuleID int64  `json:"mail_rule_id,omitempty"`
}
