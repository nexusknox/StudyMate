package testutil

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"

	"github.com/nexusknox/studymate/internal/database"
	"github.com/nexusknox/studymate/migrations"
)

// TestDBEnv names the environment variable holding the test database DSN.
const TestDBEnv = "STUDYMATE_TEST_DATABASE_URL"

// TestDB connects to the database named by STUDYMATE_TEST_DATABASE_URL,
// drops the application's objects and applies all migrations. Tests are skipped when the
// variable is unset. The database name must contain "test" as a guard
// against pointing the suite at real data.
func TestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv(TestDBEnv)
	if dsn == "" {
		t.Skipf("%s not set; skipping database integration test", TestDBEnv)
	}
	ctx := context.Background()
	db, err := database.Open(ctx, database.Options{DSN: dsn, MaxOpenConns: 10, MaxIdleConns: 2})
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	var name string
	if err := db.QueryRowContext(ctx, `SELECT current_database()`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(name, "test") {
		t.Fatalf("refusing to reset database %q: name must contain \"test\"", name)
	}

	if _, err := db.ExecContext(ctx, resetSQL); err != nil {
		t.Fatalf("reset schema: %v", err)
	}
	m, err := database.NewMigrator(db, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

// resetSQL drops every table, view, sequence, function and type in the
// public schema except those belonging to extensions. Dropping the whole
// schema would also drop the pgvector extension, which the (non-superuser)
// test role cannot create again.
const resetSQL = `
DO $$
DECLARE
	r RECORD;
BEGIN
	FOR r IN
		SELECT stmt FROM (
			-- Tables before sequences: identity sequences go with their table.
			SELECT CASE c.relkind WHEN 'S' THEN 2 ELSE 1 END AS ord, format('DROP %s IF EXISTS %s CASCADE',
				CASE c.relkind WHEN 'v' THEN 'VIEW' WHEN 'm' THEN 'MATERIALIZED VIEW'
				               WHEN 'S' THEN 'SEQUENCE' ELSE 'TABLE' END, c.oid::regclass) AS stmt
			FROM pg_class c
			WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p', 'v', 'm', 'S')
			  AND NOT EXISTS (SELECT 1 FROM pg_depend d
			                  WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')
			UNION ALL
			SELECT 3, format('DROP ROUTINE IF EXISTS %s CASCADE', p.oid::regprocedure)
			FROM pg_proc p
			WHERE p.pronamespace = 'public'::regnamespace
			  AND NOT EXISTS (SELECT 1 FROM pg_depend d
			                  WHERE d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e')
			UNION ALL
			SELECT 4, format('DROP TYPE IF EXISTS %s CASCADE', t.oid::regtype)
			FROM pg_type t
			WHERE t.typnamespace = 'public'::regnamespace AND t.typtype IN ('e', 'd')
			  AND NOT EXISTS (SELECT 1 FROM pg_depend d
			                  WHERE d.classid = 'pg_type'::regclass AND d.objid = t.oid AND d.deptype = 'e')
		) s ORDER BY ord
	LOOP
		EXECUTE r.stmt;
	END LOOP;
END
$$`
