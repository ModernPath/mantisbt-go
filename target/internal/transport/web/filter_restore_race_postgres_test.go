package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"mantisbtmodern.local/pilot/internal/reporting"
)

// SR-129-0 checks the named threshold at execution. The second project
// lookup provides a seam after the old metadata read, while the actor still
// has project membership and persistent filter permission.
func TestNamedFilterRestoreAfterRoleDowngrade(t *testing.T) {
	for _, destination := range []string{"persistent", "temporary", "reused temporary"} {
		t.Run(destination, func(t *testing.T) {
			db := openFilterDB(t)
			seedCoreSearch(t, db)
			db.exec(t, "UPDATE project_members SET role_level=70 WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
			db.exec(t, "INSERT INTO workspace_filter_policies (scope, named_threshold) VALUES ($1,70)", pilotProject)
			named := "94100000-0000-4000-8000-000000000075"
			namedFilter := db.config.Defaults(false)
			namedFilter.Search = "Quartz"
			data, err := json.Marshal(namedFilter)
			if err != nil {
				t.Fatal(err)
			}
			db.exec(t, `INSERT INTO workspace_named_filters (id,owner_id,scope,name,is_public,filter)
				VALUES ($1,$2,$3,'Named restore race',true,$4::jsonb)`, named, secondActor, pilotProject, string(data))

			config := db.pool.Config()
			config.MaxConns = 1
			pool, err := pgxpool.NewWithConfig(context.Background(), config)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(pool.Close)
			store := db.store
			store.Pool = pool
			db.server.compatibilityFilters.store = store

			working := workspacePath + "?" + db.scope + "&view=working"
			db.submit(t, db.action(t, working, db.session, "fresh", url.Values{"search": {"Granite"}}), db.session)
			before := db.working(t)
			source := working
			selectors := url.Values{"named_filter": {named}}
			if destination == "temporary" {
				selectors.Set("temporary", "true")
			}
			if destination == "reused temporary" {
				source = db.search(t, db.session, "Granite", "")
			}
			form := db.action(t, source, db.session, "restore", selectors)
			db.server.AttachProjects(&membershipRevoker{Reader: db.server.projects, afterChecks: 2, revoke: func() {
				db.exec(t, "UPDATE project_members SET role_level=25 WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
			}})
			response := visit(db.server, http.MethodPost, filterActionsPath, form, db.session, nil)
			if response.Code != 404 || response.Body.String() != "Filter unavailable.\n" || response.Header().Get("Location") != "" {
				t.Fatalf("restore after downgrade = HTTP %d, Location %q, %q", response.Code, response.Header().Get("Location"), response.Body.String())
			}
			if stored := db.working(t); !reflect.DeepEqual(stored, before) {
				t.Fatalf("unauthorized restore changed the working filter from %q to %q", before.Search, stored.Search)
			}
			permissions, err := store.Permissions(context.Background(), firstActor, pilotProject)
			if err != nil || !permissions.Persistent || permissions.Named {
				t.Fatalf("downgraded actor role = %#v, %v", permissions, err)
			}
			if destination == "reused temporary" {
				db.results(t, source, db.session, 702)
			}
			existing := 1
			if destination == "reused temporary" {
				existing++
			}
			state := db.server.compatibilityFilters.state
			for i := existing; i < 32; i++ {
				_, err := state.Apply(db.session, firstActor, pilotProject, reporting.FilterStateAction{},
					func(*reporting.FilterSnapshot) (reporting.CompatibilityFilter, error) { return before, nil })
				if err != nil {
					t.Fatalf("refused restore consumed a key slot at %d: %v", i, err)
				}
			}
			_, err = state.Apply(db.session, firstActor, pilotProject, reporting.FilterStateAction{},
				func(*reporting.FilterSnapshot) (reporting.CompatibilityFilter, error) { return before, nil })
			if !errors.Is(err, reporting.ErrFilterLimit) {
				t.Fatalf("capacity control = %v", err)
			}
			db.exec(t, "UPDATE project_members SET role_level=70 WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
			control := db.action(t, working, db.session, "restore", url.Values{"named_filter": {named}, "destination": {"summary"}})
			db.submit(t, control, db.session)
			if value := db.working(t).Search; value != "Quartz" {
				t.Fatalf("authorized restore after role returns (single runtime connection) kept %q", value)
			}
			var intact bool
			if err := db.pool.QueryRow(context.Background(), "SELECT filter=$2::jsonb FROM workspace_named_filters WHERE id=$1", named, string(data)).Scan(&intact); err != nil || !intact {
				t.Fatalf("restore changed the named definition: %v, %v", intact, err)
			}
		})
	}
}
