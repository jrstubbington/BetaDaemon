module betadaemon/core

go 1.25.0

require (
	betadaemon/pkg/dbschema v0.0.0
	betadaemon/pkg/delivery v0.0.0
	betadaemon/pkg/glucose v0.0.0
	github.com/mattn/go-sqlite3 v1.14.44
)

replace betadaemon/pkg/dbschema => ../../pkg/dbschema

replace betadaemon/pkg/delivery => ../../pkg/delivery

replace betadaemon/pkg/glucose => ../../pkg/glucose
