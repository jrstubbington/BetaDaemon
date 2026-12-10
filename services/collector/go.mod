module betadaemon/collector

go 1.25.0

require (
	betadaemon/pkg/dbschema v0.0.0
	betadaemon/pkg/delivery v0.0.0
	betadaemon/pkg/glucose v0.0.0
	github.com/joho/godotenv v1.5.1
	github.com/mattn/go-sqlite3 v1.14.44
	golang.org/x/oauth2 v0.36.0
	golang.org/x/time v0.15.0
)

replace betadaemon/pkg/dbschema => ../../pkg/dbschema

replace betadaemon/pkg/delivery => ../../pkg/delivery

replace betadaemon/pkg/glucose => ../../pkg/glucose

require cloud.google.com/go/compute/metadata v0.3.0 // indirect
