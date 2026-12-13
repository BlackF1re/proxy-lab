//go:build sqlite_cgo

package check

import _ "github.com/mattn/go-sqlite3"

const labSQLiteDriver = "sqlite3"
