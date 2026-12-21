// SPDX-License-Identifier: AGPL-3.0-or-later

package fsync

// Dir skips directory handles: Windows FlushFileBuffers requires write access.
// Callers still sync every file before publishing it.
func Dir(string) error { return nil }
