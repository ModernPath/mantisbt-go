package web

import (
	"net/http"
	"net/url"
	"slices"
	"testing"

	"mantisbtmodern.local/pilot/internal/app"
	reportingpostgres "mantisbtmodern.local/pilot/internal/reporting/postgres"
)

// SR-329-0: all registered probe types use the actual compatibility route and
// authorized PostgreSQL projection. Working and temporary merge both retain
// omitted options while the two state stores remain independent.
func TestRegisteredTypedFiltersInPostgres(t *testing.T) {
	db := openFilterDB(t)
	config, provider := app.PilotCompatibility(20, false)
	app.EnablePilotTypedFilterProbe(&config, &provider)
	queue := reportingpostgres.NewQueue(db.pool, db.access, provider)
	db.server.AttachQueue(queue)
	if err := db.server.AttachCompatibilityFilters(config, db.store, queue); err != nil {
		t.Fatal(err)
	}
	for _, ordinal := range []int{701, 702, 703} {
		db.issue(t, ordinal, firstActor, "Typed probe", "", "", "", "new", "public")
	}

	const prefix = "pilottypedfilterprobe_"
	temporaryDefault := db.search(t, db.session, "", "")
	db.results(t, temporaryDefault, db.session, 702)
	working := workspacePath + "?" + db.scope + "&view=working"
	submitted := func() url.Values {
		return url.Values{
			prefix + "flag":          {"1"},
			prefix + "text":          {"quartz"},
			prefix + "number_list[]": {"11", "33"},
			prefix + "text_list[]":   {"north", "south"},
		}
	}
	temporary := db.search(t, db.session, "", "&"+submitted().Encode())
	db.results(t, temporary, db.session, 703)
	persisted := db.submit(t, db.action(t, working, db.session, "fresh", submitted()), db.session)
	db.results(t, persisted, db.session, 703)
	prior := db.working(t)
	if got := prior.Plugins[prefix+"number_list"].Numbers; !slices.Equal(got, []int64{11, 33}) {
		t.Fatalf("persisted number options = %v", got)
	}

	merge := func() url.Values {
		return url.Values{prefix + "flag": {"0"}, prefix + "text_list[]": {"north"}}
	}
	reused := db.submit(t, db.action(t, temporary, db.session, "merge", merge()), db.session)
	if reused != temporary {
		t.Fatal("temporary merge changed its key")
	}
	db.results(t, reused, db.session, 701)
	if current := db.working(t); !current.Plugins[prefix+"flag"].Boolean ||
		!slices.Equal(current.Plugins[prefix+"text_list"].Strings, []string{"north", "south"}) {
		t.Fatal("temporary merge changed the persisted working settings")
	}
	merged := db.submit(t, db.action(t, persisted, db.session, "merge", merge()), db.session)
	db.results(t, merged, db.session, 701)
	if current := db.working(t); current.Plugins[prefix+"flag"].Boolean ||
		current.Plugins[prefix+"text"].String != "quartz" ||
		!slices.Equal(current.Plugins[prefix+"text_list"].Strings, []string{"north"}) ||
		!slices.Equal(current.Plugins[prefix+"number_list"].Numbers, []int64{11, 33}) {
		t.Fatal("persistent merge did not preserve the omitted typed settings")
	}

	for _, bad := range []url.Values{
		{prefix + "text": {"missing"}},
		{prefix + "text_list[]": {"missing"}},
		{prefix + "number_list[]": {"99"}},
	} {
		temporary = db.search(t, db.session, "", "&"+bad.Encode())
		db.results(t, temporary, db.session, 702)
	}
	malformed := visit(db.server, http.MethodGet,
		searchFilterPath+"?"+db.scope+"&"+prefix+"flag=unexpected", "", db.session, filterNavigation)
	if malformed.Code != 400 || malformed.Body.String() != "Invalid issue filter.\n" {
		t.Fatalf("invalid typed Boolean = %d %q", malformed.Code, malformed.Body.String())
	}
}
