module betadaemon/core

go 1.25.0

require (
	betadaemon/pkg/dbschema v0.0.0
	betadaemon/pkg/delivery v0.0.0
	betadaemon/pkg/glucose v0.0.0
	github.com/mattn/go-sqlite3 v1.14.44
)

require (
	github.com/SherClockHolmes/webpush-go v1.4.0 // indirect
	github.com/golang-jwt/jwt/v5 v5.2.1 // indirect
	golang.org/x/crypto v0.31.0 // indirect
)

replace betadaemon/pkg/dbschema => ../../pkg/dbschema

replace betadaemon/pkg/delivery => ../../pkg/delivery

replace betadaemon/pkg/glucose => ../../pkg/glucose
