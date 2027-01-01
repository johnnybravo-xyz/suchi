// SPDX-License-Identifier: AGPL-3.0-or-later

package db_test

import (
	"testing"

	"github.com/johnnybravo-xyz/suchi/core/db/migrations"
)

func TestOCRReviewInvalidation(t *testing.T) {
	d, log := openSetDB(t)
	if err := migrations.Prepare(t.Context(), d, log); err != nil {
		t.Fatal(err)
	}
	execMigrationFixture(t, d, `
		INSERT INTO users(id, email, display_name, role, created_at, updated_at) VALUES (1, 'a@b.c', 'a', 'admin', 0, 0);
		INSERT INTO jd_areas(system_id, code_start, code_end, name, position) VALUES (1, 10, 19, 'test', 0);
		INSERT INTO jd_categories(system_id, id, area_start, code, name, system) VALUES (1, 1, 10, 11, 'inbox', 1);
		INSERT INTO documents(system_id, id, owner_id, original_blob, original_size, content, jd_category_id, created_at, updated_at) VALUES
			(1, 100, 1, 'sha_a', 1, NULL, 1, 0, 0),
			(1, 101, 1, 'sha_b', 1, 'existing', 1, 0, 0);
		INSERT INTO ocr_reviews(document_id, content) VALUES (100, 'first'), (101, 'other');
		INSERT OR REPLACE INTO ocr_reviews(document_id, content) VALUES (100, 'replacement');
		UPDATE documents SET title='new', content=content, original_blob=original_blob WHERE id=100`)
	assertMigrationScalar(t, d, `SELECT count(*) FROM ocr_reviews`, 2)
	assertMigrationScalar(t, d, `SELECT count(*) FROM ocr_reviews WHERE document_id=100 AND content='replacement' AND id>2`, 1)
	execMigrationFixture(t, d, `UPDATE documents SET content='edited' WHERE id=100`)
	assertMigrationScalar(t, d, `SELECT count(*) FROM ocr_reviews WHERE document_id=100`, 0)
	assertMigrationScalar(t, d, `SELECT count(*) FROM ocr_reviews WHERE document_id=101`, 1)
	execMigrationFixture(t, d, `
		INSERT INTO ocr_reviews(document_id, content) VALUES (100, 'next');
		UPDATE documents SET original_blob='sha_c' WHERE id=100`)
	assertMigrationScalar(t, d, `SELECT count(*) FROM ocr_reviews WHERE document_id=100`, 0)
	execMigrationFixture(t, d, `DELETE FROM documents WHERE id=101`)
	assertMigrationScalar(t, d, `SELECT count(*) FROM ocr_reviews`, 0)
}
