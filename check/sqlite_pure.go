//go:build !sqlite_cgo

package check

import _ "modernc.org/sqlite"

const labSQLiteDriver = "sqlite"
