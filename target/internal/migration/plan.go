package migration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"sort"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

type action int

const (
	actInsert action = iota
	actLoaded
	actChanged
	actHold
)

// step is the outcome of one source row in one load.
type step struct {
	group, key, digest string
	action             action
	reason, detail     string
	// write runs inside the batch transaction and returns the target ID.
	write func(ctx context.Context, tx pgx.Tx, ports Ports) (string, error)
}

// unit is the smallest set of rows that commit together, such as an issue
// with its history events. SR-379 c:8f011ba0
type unit struct {
	group, key string
	bytes      int64
	steps      []step
}

// keyEntry is one stored key-map entry.
type keyEntry struct {
	target, digest string
}

// keyMap holds the stored key map of one source instance by group and key.
type keyMap map[string]map[string]keyEntry

func (m keyMap) get(group, key string) (keyEntry, bool) {
	entry, ok := m[group][key]
	return entry, ok
}

// ActorMap maps a legacy account number to a Go actor ID.
type ActorMap map[int64]string

// planner applies transform version 1 to a verified bundle.
type planner struct {
	bundle   Bundle
	instance string
	stored   keyMap
	actors   ActorMap

	rows map[string]map[string]StagedRow

	// presence of rows in Go after this load: inserted now or already linked.
	present map[string]map[string]string // group -> key -> target ID
	held    map[string]map[string]string // group -> key -> reason

	parent      map[int64]int64 // kept parent link by child project
	inheritance map[int64]map[int64]bool
	copies      map[string]map[int64]string // category key -> project -> target ID
	ownCategory map[string]string           // category key -> own Go row ID
	noteEvents  map[string][]StagedRow      // note key -> its note and file events
}

func newPlanner(bundle Bundle, stored keyMap, actors ActorMap) *planner {
	p := &planner{
		bundle: bundle, instance: bundle.Manifest.SourceInstance, stored: stored, actors: actors,
		rows: map[string]map[string]StagedRow{}, present: map[string]map[string]string{},
		held: map[string]map[string]string{}, parent: map[int64]int64{},
		inheritance: map[int64]map[int64]bool{}, copies: map[string]map[int64]string{},
		ownCategory: map[string]string{}, noteEvents: map[string][]StagedRow{},
	}
	for _, group := range append(Groups, GroupCategoryCopy) {
		p.rows[group] = map[string]StagedRow{}
		p.present[group] = map[string]string{}
		p.held[group] = map[string]string{}
	}
	for group, rows := range bundle.Rows {
		for _, row := range rows {
			p.rows[group][row.Key] = row
		}
	}
	return p
}

func key(id int64) string { return strconv.FormatInt(id, 10) }

func (p *planner) target(group, sourceKey string) string {
	if entry, ok := p.stored.get(group, sourceKey); ok {
		return entry.target
	}
	return TargetID(p.instance, group, sourceKey)
}

func (p *planner) actor(id int64) (string, bool) {
	if id <= 0 {
		return "", false
	}
	actor, ok := p.actors[id]
	return actor, ok && actor != ""
}

// classify checks the stored key map: a linked row with the same digest is
// skipped, one with a different digest is recorded as changed after load.
// SR-380 c:d7d35daa
func (p *planner) classify(group string, row StagedRow) (step, bool) {
	entry, ok := p.stored.get(group, row.Key)
	if !ok {
		return step{}, false
	}
	p.present[group][row.Key] = entry.target
	if entry.digest == row.SHA256 {
		return step{group: group, key: row.Key, digest: row.SHA256, action: actLoaded}, true
	}
	return step{group: group, key: row.Key, digest: row.SHA256, action: actChanged, reason: ReasonChangedAfterLoad,
		detail: "payload digest differs from the loaded row"}, true
}

func (p *planner) hold(group, sourceKey, digest, reason, detail string) step {
	p.held[group][sourceKey] = reason
	return step{group: group, key: sourceKey, digest: digest, action: actHold, reason: reason, detail: detail}
}

func (p *planner) insert(group string, row StagedRow, target string, write func(ctx context.Context, tx pgx.Tx, ports Ports) (string, error)) step {
	if target != "" {
		p.present[group][row.Key] = target
	} else {
		p.present[group][row.Key] = "pending"
	}
	return step{group: group, key: row.Key, digest: row.SHA256, action: actInsert, write: write}
}

func (p *planner) isPresent(group, sourceKey string) (string, bool) {
	target, ok := p.present[group][sourceKey]
	return target, ok
}

// plan returns the units of every stage in load order.
func (p *planner) plan() ([][]unit, error) {
	stages := []func() ([]unit, error){
		p.planActors, p.planProjects, p.planCategories, p.planMemberships,
		p.planIssues, p.planNotes, p.planRelationships, p.planMonitors, p.planAttachments,
	}
	result := make([][]unit, 0, len(stages))
	for _, stage := range stages {
		units, err := stage()
		if err != nil {
			return nil, err
		}
		result = append(result, units)
	}
	return result, nil
}

// SR-379 c:8f011ba0 actor aliases first; an unmapped account is held. SR-381 c:7842821f
func (p *planner) planActors() ([]unit, error) {
	var units []unit
	for _, row := range p.bundle.Rows[GroupActors] {
		id, err := row.Row.Int("id")
		if err != nil {
			return nil, err
		}
		if s, ok := p.classify(GroupActors, row); ok {
			units = append(units, unit{group: GroupActors, key: row.Key, steps: []step{s}})
			continue
		}
		actor, ok := p.actor(id)
		if !ok {
			units = append(units, unit{group: GroupActors, key: row.Key, steps: []step{
				p.hold(GroupActors, row.Key, row.SHA256, ReasonUnmappedActor, "account is not in the actor map")}})
			continue
		}
		legacy := id
		units = append(units, unit{group: GroupActors, key: row.Key, steps: []step{
			p.insert(GroupActors, row, actor, func(ctx context.Context, tx pgx.Tx, ports Ports) (string, error) {
				return actor, ports.InsertActorAlias(ctx, tx, legacy, actor)
			})}})
	}
	return units, nil
}

// planProjects keeps the first parent link of a child by hierarchy key and
// holds a later link or one that closes a cycle. SR-381 c:5011001a
func (p *planner) planProjects() ([]unit, error) {
	projectHeld := map[int64]string{}
	for _, row := range p.bundle.Rows[GroupProjects] {
		id, err := row.Row.Int("id")
		if err != nil {
			return nil, err
		}
		state, err := row.Row.Int("view_state")
		if err != nil {
			return nil, err
		}
		if _, ok := p.stored.get(GroupProjects, row.Key); ok {
			continue
		}
		if _, ok := visibility(state); !ok {
			projectHeld[id] = ReasonUnmappedEnum
		}
	}
	linkSteps := map[int64][]step{}
	var strayLinks []step
	for _, row := range p.bundle.Rows[GroupHierarchy] {
		parent, err := row.Row.Int("parent_id")
		if err != nil {
			return nil, err
		}
		child, err := row.Row.Int("child_id")
		if err != nil {
			return nil, err
		}
		_, childInBundle := p.rows[GroupProjects][key(child)]
		_, parentInBundle := p.rows[GroupProjects][key(parent)]
		if s, ok := p.classify(GroupHierarchy, row); ok {
			if s.action == actLoaded {
				p.parent[child] = parent
			}
			if childInBundle {
				linkSteps[child] = append(linkSteps[child], s)
			} else {
				strayLinks = append(strayLinks, s)
			}
			continue
		}
		var held step
		switch {
		case !childInBundle || !parentInBundle:
			held = p.hold(GroupHierarchy, row.Key, row.SHA256, ReasonMissingReference, "parent or child project is not in the bundle")
		case projectHeld[parent] != "" || projectHeld[child] != "":
			held = p.hold(GroupHierarchy, row.Key, row.SHA256, ReasonMissingReference, "parent or child project is held")
		case parent == child:
			held = p.hold(GroupHierarchy, row.Key, row.SHA256, "parent cycle", "a project cannot be its own parent")
		case p.hasParent(child):
			held = p.hold(GroupHierarchy, row.Key, row.SHA256, "second parent", "the project keeps its first parent link")
		case p.reaches(parent, child):
			held = p.hold(GroupHierarchy, row.Key, row.SHA256, "parent cycle", "the link would close a parent cycle")
		default:
			p.parent[child] = parent
			target := p.target(GroupProjects, key(child))
			linkSteps[child] = append(linkSteps[child], p.insert(GroupHierarchy, row, target,
				func(context.Context, pgx.Tx, Ports) (string, error) { return target, nil }))
			continue
		}
		if childInBundle {
			linkSteps[child] = append(linkSteps[child], held)
		} else {
			strayLinks = append(strayLinks, held)
		}
	}
	// parent-first order: by depth, then source key.
	ordered := append([]StagedRow(nil), p.bundle.Rows[GroupProjects]...)
	depth := func(row StagedRow) int {
		id, _ := row.Row.Int("id")
		count := 0
		for parent, ok := p.parent[id]; ok && count < len(ordered)+1; parent, ok = p.parent[parent] {
			count++
		}
		return count
	}
	sort.SliceStable(ordered, func(i, j int) bool { return depth(ordered[i]) < depth(ordered[j]) })
	var units []unit
	for _, row := range ordered {
		id, _ := row.Row.Int("id")
		var steps []step
		if s, ok := p.classify(GroupProjects, row); ok {
			steps = append(steps, s)
		} else if reason := projectHeld[id]; reason != "" {
			steps = append(steps, p.hold(GroupProjects, row.Key, row.SHA256, reason, "project view state has no Go visibility"))
		} else {
			state, _ := row.Row.Int("view_state")
			public, _ := visibility(state)
			project := Project{
				ID: p.target(GroupProjects, row.Key), LegacyID: id, Name: row.Row.Text("name"),
				Enabled: row.Row.Bool("enabled"), Public: public == "public",
				InitialStatus: "new", InitialResolution: "open", InitialVisibility: "public",
			}
			if parent, ok := p.parent[id]; ok {
				parentID := p.target(GroupProjects, key(parent))
				project.ParentID = &parentID
			}
			steps = append(steps, p.insert(GroupProjects, row, project.ID, func(ctx context.Context, tx pgx.Tx, ports Ports) (string, error) {
				return project.ID, ports.InsertProject(ctx, tx, project) // SR-379 c:5774cc0e
			}))
		}
		steps = append(steps, linkSteps[id]...)
		units = append(units, unit{group: GroupProjects, key: row.Key, steps: steps})
	}
	for _, s := range strayLinks {
		units = append(units, unit{group: GroupProjects, key: "hierarchy:" + s.key, steps: []step{s}})
	}
	p.computeInheritance()
	return units, nil
}

func (p *planner) hasParent(child int64) bool {
	_, ok := p.parent[child]
	return ok
}

// reaches reports whether start reaches target through kept parent links.
func (p *planner) reaches(start, target int64) bool {
	seen := map[int64]bool{}
	for current := start; !seen[current]; {
		if current == target {
			return true
		}
		seen[current] = true
		next, ok := p.parent[current]
		if !ok {
			return false
		}
		current = next
	}
	return false
}

// computeInheritance follows legacy project_hierarchy_inheritance over the
// enabled projects of the bundle, with subprojects_inherit_categories ON:
// inherit_global reaches project 0 and inherit_parent each parent link.
func (p *planner) computeInheritance() {
	enabled := map[int64]bool{}
	global := map[int64]bool{}
	for _, row := range p.bundle.Rows[GroupProjects] {
		id, _ := row.Row.Int("id")
		if row.Row.Bool("enabled") {
			enabled[id] = true
			global[id] = row.Row.Bool("inherit_global")
		}
	}
	parents := map[int64][]int64{}
	for _, row := range p.bundle.Rows[GroupHierarchy] {
		child, _ := row.Row.Int("child_id")
		parent, _ := row.Row.Int("parent_id")
		if enabled[child] && row.Row.Bool("inherit_parent") {
			parents[child] = append(parents[child], parent)
		}
	}
	for project := range enabled {
		reach := map[int64]bool{project: true}
		queue := []int64{project}
		for len(queue) > 0 {
			current := queue[0]
			queue = queue[1:]
			if !enabled[current] {
				continue
			}
			next := parents[current]
			if global[current] {
				next = append([]int64{0}, next...)
			}
			for _, parent := range next {
				if !reach[parent] {
					reach[parent] = true
					queue = append(queue, parent)
				}
			}
		}
		p.inheritance[project] = reach
	}
}

// planCategories writes a category for its own project and a copy for each
// loaded enabled project whose inheritance reaches it, and for each disabled
// project with an issue in it. SR-379 c:5774cc0e
func (p *planner) planCategories() ([]unit, error) {
	usedByDisabled := map[string]map[int64]bool{}
	for _, row := range p.bundle.Rows[GroupIssues] {
		project, _ := row.Row.Int("project_id")
		category, _ := row.Row.Int("category_id")
		projectRow, ok := p.rows[GroupProjects][key(project)]
		if !ok || projectRow.Row.Bool("enabled") {
			continue
		}
		if usedByDisabled[key(category)] == nil {
			usedByDisabled[key(category)] = map[int64]bool{}
		}
		usedByDisabled[key(category)][project] = true
	}
	var projectIDs []int64
	for _, row := range p.bundle.Rows[GroupProjects] {
		id, _ := row.Row.Int("id")
		projectIDs = append(projectIDs, id)
	}
	sort.Slice(projectIDs, func(i, j int) bool { return key(projectIDs[i]) < key(projectIDs[j]) })
	var units []unit
	for _, row := range p.bundle.Rows[GroupCategories] {
		owner, err := row.Row.Int("project_id")
		if err != nil {
			return nil, err
		}
		status, err := row.Row.Int("status")
		if err != nil {
			return nil, err
		}
		handler, _ := row.Row.Int("user_id")
		u := unit{group: GroupCategories, key: row.Key}
		var targets []int64
		_, ownPresent := p.isPresent(GroupProjects, key(owner))
		for _, project := range projectIDs {
			if project == owner {
				continue
			}
			if _, ok := p.isPresent(GroupProjects, key(project)); !ok {
				continue
			}
			if p.inheritance[project][owner] || usedByDisabled[row.Key][project] {
				targets = append(targets, project)
			}
		}
		if s, ok := p.classify(GroupCategories, row); ok {
			p.ownCategory[row.Key] = p.present[GroupCategories][row.Key]
			u.steps = append(u.steps, s)
		} else {
			if status != 0 && status != 1 {
				u.steps = append(u.steps, p.hold(GroupCategories, row.Key, row.SHA256, ReasonUnmappedEnum, "category status has no Go mapping"))
				units = append(units, u)
				continue
			}
			var defaultHandler *string
			if handler != 0 {
				actor, ok := p.actor(handler)
				if !ok {
					u.steps = append(u.steps, p.hold(GroupCategories, row.Key, row.SHA256, ReasonUnmappedActor, "default handler is not in the actor map"))
					units = append(units, u)
					continue
				}
				defaultHandler = &actor
			}
			if !ownPresent && len(targets) == 0 && !p.anyCopyStored(row.Key) {
				u.steps = append(u.steps, p.hold(GroupCategories, row.Key, row.SHA256, ReasonNoTargetProject, "no loaded project owns or inherits the category"))
				units = append(units, u)
				continue
			}
			if ownPresent {
				category := Category{ID: p.target(GroupCategories, row.Key), ProjectID: p.target(GroupProjects, key(owner)),
					Name: row.Row.Text("name"), Enabled: status == 1, DefaultHandler: defaultHandler}
				p.ownCategory[row.Key] = category.ID
				u.steps = append(u.steps, p.insert(GroupCategories, row, category.ID, func(ctx context.Context, tx pgx.Tx, ports Ports) (string, error) {
					return category.ID, ports.InsertCategory(ctx, tx, category)
				}))
			}
		}
		for _, project := range targets {
			copyKey := row.Key + "/" + key(project)
			copyRow := StagedRow{Key: copyKey, SHA256: row.SHA256, Row: row.Row}
			if p.copies[row.Key] == nil {
				p.copies[row.Key] = map[int64]string{}
			}
			if s, ok := p.classify(GroupCategoryCopy, copyRow); ok {
				p.copies[row.Key][project] = p.present[GroupCategoryCopy][copyKey]
				if s.action == actChanged && len(u.steps) > 0 && u.steps[0].action == actChanged {
					continue // the source category is already recorded as changed
				}
				if s.action == actChanged {
					s.group, s.key = GroupCategories, row.Key
				}
				u.steps = append(u.steps, s)
				continue
			}
			if status != 0 && status != 1 {
				continue
			}
			var defaultHandler *string
			if handler != 0 {
				actor, ok := p.actor(handler)
				if !ok {
					continue
				}
				defaultHandler = &actor
			}
			category := Category{ID: p.target(GroupCategoryCopy, copyKey), ProjectID: p.target(GroupProjects, key(project)),
				Name: row.Row.Text("name"), Enabled: status == 1, DefaultHandler: defaultHandler}
			p.copies[row.Key][project] = category.ID
			u.steps = append(u.steps, p.insert(GroupCategoryCopy, copyRow, category.ID, func(ctx context.Context, tx pgx.Tx, ports Ports) (string, error) {
				return category.ID, ports.InsertCategory(ctx, tx, category)
			}))
		}
		units = append(units, u)
	}
	return units, nil
}

func (p *planner) anyCopyStored(categoryKey string) bool {
	prefix := categoryKey + "/"
	for stored := range p.stored[GroupCategoryCopy] {
		if len(stored) > len(prefix) && stored[:len(prefix)] == prefix {
			return true
		}
	}
	return false
}

// categoryFor resolves the Go category of an issue's project: the
// project's own category or the copy written for it.
func (p *planner) categoryFor(categoryKey string, project int64) (string, bool) {
	row, ok := p.rows[GroupCategories][categoryKey]
	if !ok || p.held[GroupCategories][categoryKey] != "" {
		return "", false
	}
	owner, _ := row.Row.Int("project_id")
	if owner == project {
		target, ok := p.ownCategory[categoryKey]
		return target, ok
	}
	if target, ok := p.copies[categoryKey][project]; ok {
		return target, true
	}
	if entry, ok := p.stored.get(GroupCategoryCopy, categoryKey+"/"+key(project)); ok {
		return entry.target, true
	}
	return "", false
}

// SR-379 c:5774cc0e membership role levels. SR-381 c:7842821f unmapped actors are held alone.
func (p *planner) planMemberships() ([]unit, error) {
	var units []unit
	for _, row := range p.bundle.Rows[GroupMemberships] {
		u := unit{group: GroupMemberships, key: row.Key}
		if s, ok := p.classify(GroupMemberships, row); ok {
			units = append(units, unit{group: GroupMemberships, key: row.Key, steps: []step{s}})
			continue
		}
		project, _ := row.Row.Int("project_id")
		user, _ := row.Row.Int("user_id")
		level, _ := row.Row.Int("access_level")
		projectID, present := p.isPresent(GroupProjects, key(project))
		actor, mapped := p.actor(user)
		switch {
		case !present:
			u.steps = append(u.steps, p.hold(GroupMemberships, row.Key, row.SHA256, ReasonMissingReference, "project is not loaded"))
		case !roleLevels[level]:
			u.steps = append(u.steps, p.hold(GroupMemberships, row.Key, row.SHA256, ReasonUnmappedEnum, "access level has no role level"))
		case !mapped:
			u.steps = append(u.steps, p.hold(GroupMemberships, row.Key, row.SHA256, ReasonUnmappedActor, "member is not in the actor map"))
		default:
			membership := Membership{ProjectID: projectID, ActorID: actor, RoleLevel: int16(level)}
			target := TargetID(p.instance, GroupMemberships, row.Key)
			u.steps = append(u.steps, p.insert(GroupMemberships, row, target, func(ctx context.Context, tx pgx.Tx, ports Ports) (string, error) {
				return target, ports.InsertMembership(ctx, tx, membership)
			}))
		}
		units = append(units, u)
	}
	return units, nil
}

func (p *planner) byIssue(group, field string) map[int64][]StagedRow {
	result := map[int64][]StagedRow{}
	for _, row := range p.bundle.Rows[group] {
		issue, _ := row.Row.Int(field)
		result[issue] = append(result[issue], row)
	}
	return result
}

// issueHold returns why a new issue cannot load. SR-379 c:9c887623, SR-381 c:7842821f, c:5011001a
func (p *planner) issueHold(row StagedRow, history, notes, files []StagedRow) (string, string) {
	project, _ := row.Row.Int("project_id")
	if _, ok := p.isPresent(GroupProjects, key(project)); !ok {
		return ReasonMissingReference, "project is not loaded"
	}
	status, _ := row.Row.Int("status")
	resolution, _ := row.Row.Int("resolution")
	state, _ := row.Row.Int("view_state")
	if _, ok := issueStatus[status]; !ok {
		return ReasonUnmappedEnum, "status " + key(status)
	}
	if _, ok := issueResolution[resolution]; !ok {
		return ReasonUnmappedEnum, "resolution " + key(resolution)
	}
	if _, ok := visibility(state); !ok {
		return ReasonUnmappedEnum, "view state " + key(state)
	}
	for _, event := range history {
		code, _ := event.Row.Int("type")
		if _, ok := HistoryEventType(code); !ok {
			return ReasonUnmappedEnum, "history " + event.Key + " type " + key(code)
		}
	}
	reporter, _ := row.Row.Int("reporter_id")
	if _, ok := p.actor(reporter); !ok {
		return ReasonUnmappedActor, "reporter " + key(reporter)
	}
	if handler, _ := row.Row.Int("handler_id"); handler != 0 {
		if _, ok := p.actor(handler); !ok {
			return ReasonUnmappedActor, "handler " + key(handler)
		}
	}
	for _, event := range history {
		user, _ := event.Row.Int("user_id")
		if _, ok := p.actor(user); !ok {
			return ReasonUnmappedActor, "history " + event.Key + " actor " + key(user)
		}
	}
	for _, note := range notes {
		user, _ := note.Row.Int("reporter_id")
		if _, ok := p.actor(user); !ok {
			return ReasonUnmappedActor, "note " + note.Key + " author " + key(user)
		}
	}
	for _, file := range files {
		user, _ := file.Row.Int("user_id")
		if _, ok := p.actor(user); !ok {
			return ReasonUnmappedActor, "attachment " + file.Key + " uploader " + key(user)
		}
	}
	if !row.Row.Has("description") {
		return ReasonMissingReference, "issue text is not in the bundle"
	}
	category, _ := row.Row.Int("category_id")
	if _, ok := p.categoryFor(key(category), project); !ok {
		return ReasonMissingReference, "category " + key(category) + " is neither the project's own nor written for it"
	}
	return "", ""
}

// noteOf returns the note key a note or file event names, if any.
func noteOf(event StagedRow) string {
	code, _ := event.Row.Int("type")
	value := event.Row.Text("old_value")
	if code == 11 || code == 9 || code == 10 {
		value = event.Row.Text("new_value")
	}
	if number, err := strconv.ParseInt(value, 10, 64); err == nil && number > 0 {
		return key(number)
	}
	return ""
}

// SR-379 c:8f011ba0 an issue and its history events commit in one unit.
func (p *planner) planIssues() ([]unit, error) {
	history := p.byIssue(GroupHistory, "bug_id")
	notes := p.byIssue(GroupNotes, "bug_id")
	files := p.byIssue(GroupAttachments, "bug_id")
	var units []unit
	for _, row := range p.bundle.Rows[GroupIssues] {
		id, _ := row.Row.Int("id")
		u := unit{group: GroupIssues, key: row.Key}
		var reason, detail string
		if s, ok := p.classify(GroupIssues, row); ok {
			u.steps = append(u.steps, s)
		} else if reason, detail = p.issueHold(row, history[id], notes[id], files[id]); reason != "" {
			u.steps = append(u.steps, p.hold(GroupIssues, row.Key, row.SHA256, reason, detail))
		} else {
			issue := p.transformIssue(row)
			u.steps = append(u.steps, p.insert(GroupIssues, row, issue.ID, func(ctx context.Context, tx pgx.Tx, ports Ports) (string, error) {
				return issue.ID, ports.InsertIssue(ctx, tx, issue)
			}))
		}
		issueID, issuePresent := p.isPresent(GroupIssues, row.Key)
		for _, event := range history[id] {
			if s, ok := p.classify(GroupHistory, event); ok {
				u.steps = append(u.steps, s)
				continue
			}
			if reason != "" {
				// SR-381 c:7842821f the history of a held issue is held with its reason.
				u.steps = append(u.steps, p.hold(GroupHistory, event.Key, event.SHA256, reason, "issue "+row.Key+" is held"))
				continue
			}
			code, _ := event.Row.Int("type")
			eventType, _ := HistoryEventType(code)
			user, _ := event.Row.Int("user_id")
			actor, _ := p.actor(user)
			at := epochOf(event.Row, "date_modified")
			switch placeHistory(code, event.Row.Text("field_name")) {
			case historyNotLoaded:
				u.steps = append(u.steps, p.hold(GroupHistory, event.Key, event.SHA256, ReasonViewerDependent,
					"legacy shows "+eventType+" by viewer; kept in the bundle"))
			case historyNote, historyFile:
				noteKey := noteOf(event)
				noteRow, ok := p.rows[GroupNotes][noteKey]
				noteIssue, _ := noteRow.Row.Int("bug_id")
				if noteKey != "" && ok && noteIssue == id {
					p.noteEvents[noteKey] = append(p.noteEvents[noteKey], event)
					continue
				}
				if placeHistory(code, "") == historyFile && noteKey == "" {
					fileEvent := HistoryEvent{IssueID: issueID, ActorID: actor, EventType: eventType, CreatedAt: at}
					u.steps = append(u.steps, p.insert(GroupHistory, event, "", func(ctx context.Context, tx pgx.Tx, ports Ports) (string, error) {
						activity, err := ports.InsertAttachmentActivity(ctx, tx, fileEvent)
						return "attachment_activity:" + strconv.FormatInt(activity, 10), err
					}))
					continue
				}
				u.steps = append(u.steps, p.hold(GroupHistory, event.Key, event.SHA256, ReasonMissingReference, "note "+noteKey+" is not in the bundle"))
			default:
				if !issuePresent {
					u.steps = append(u.steps, p.hold(GroupHistory, event.Key, event.SHA256, ReasonMissingReference, "issue is not loaded"))
					continue
				}
				historyEvent := HistoryEvent{IssueID: issueID, ActorID: actor, EventType: eventType, CreatedAt: at}
				u.steps = append(u.steps, p.insert(GroupHistory, event, "", func(ctx context.Context, tx pgx.Tx, ports Ports) (string, error) {
					historyID, err := ports.InsertIssueHistory(ctx, tx, historyEvent)
					return "issue_history:" + strconv.FormatInt(historyID, 10), err
				}))
			}
		}
		units = append(units, u)
	}
	// history of issues that are not in the bundle
	for issue, events := range history {
		if _, ok := p.rows[GroupIssues][key(issue)]; ok {
			continue
		}
		for _, event := range events {
			if s, ok := p.classify(GroupHistory, event); ok {
				units = append(units, unit{group: GroupIssues, key: "history:" + event.Key, steps: []step{s}})
				continue
			}
			units = append(units, unit{group: GroupIssues, key: "history:" + event.Key, steps: []step{
				p.hold(GroupHistory, event.Key, event.SHA256, ReasonMissingReference, "issue is not in the bundle")}})
		}
	}
	sort.SliceStable(units, func(i, j int) bool { return units[i].key < units[j].key })
	return units, nil
}

func epochOf(row Row, field string) time.Time {
	seconds, _ := row.Int(field)
	return epoch(seconds)
}

func (p *planner) transformIssue(row StagedRow) Issue {
	id, _ := row.Row.Int("id")
	project, _ := row.Row.Int("project_id")
	category, _ := row.Row.Int("category_id")
	status, _ := row.Row.Int("status")
	resolution, _ := row.Row.Int("resolution")
	state, _ := row.Row.Int("view_state")
	reporter, _ := row.Row.Int("reporter_id")
	handler, _ := row.Row.Int("handler_id")
	reporterID, _ := p.actor(reporter)
	categoryID, _ := p.categoryFor(key(category), project)
	visible, _ := visibility(state)
	number := func(field string) int64 { value, _ := row.Row.Int(field); return value }
	issue := Issue{
		ID: p.target(GroupIssues, row.Key), LegacyID: id, ProjectID: p.target(GroupProjects, key(project)),
		CategoryID: categoryID, ReporterID: reporterID, Summary: row.Row.Text("summary"),
		Description: row.Row.Text("description"), Steps: row.Row.Text("steps_to_reproduce"),
		AdditionalInformation: row.Row.Text("additional_information"),
		Status:                issueStatus[status], Resolution: issueResolution[resolution], Visibility: visible,
		LegacyStatus: status, LegacyResolution: resolution,
		Severity: number("severity"), Priority: number("priority"), Reproducibility: number("reproducibility"),
		Projection: number("projection"), Build: row.Row.Text("build"), Version: row.Row.Text("version"),
		FixedInVersion: row.Row.Text("fixed_in_version"), TargetVersion: row.Row.Text("target_version"),
		Platform: row.Row.Text("platform"), OS: row.Row.Text("os"), OSBuild: row.Row.Text("os_build"),
		Sticky:    row.Row.Bool("sticky"),
		CreatedAt: epochOf(row.Row, "date_submitted"), UpdatedAt: epochOf(row.Row, "last_updated"),
	}
	if handler != 0 {
		assignee, _ := p.actor(handler)
		issue.AssigneeID = &assignee
	}
	return issue
}

// issueReason is the reason an issue's dependents are held with, if any.
func (p *planner) issueReason(issue int64) (string, string, bool) {
	if reason := p.held[GroupIssues][key(issue)]; reason != "" {
		return reason, "issue " + key(issue) + " is held", false
	}
	target, ok := p.isPresent(GroupIssues, key(issue))
	if !ok {
		return ReasonMissingReference, "issue " + key(issue) + " is not loaded", false
	}
	return target, "", true
}

// SR-379 c:5774cc0e notes; note and file events load as activity with their note.
func (p *planner) planNotes() ([]unit, error) {
	var units []unit
	for _, row := range p.bundle.Rows[GroupNotes] {
		u := unit{group: GroupNotes, key: row.Key}
		issue, _ := row.Row.Int("bug_id")
		noteReason := ""
		if s, ok := p.classify(GroupNotes, row); ok {
			u.steps = append(u.steps, s)
		} else {
			issueID, detail, ok := p.issueReason(issue)
			state, _ := row.Row.Int("view_state")
			author, _ := row.Row.Int("reporter_id")
			actor, mapped := p.actor(author)
			visible, known := visibility(state)
			switch {
			case !ok:
				noteReason = issueID
				u.steps = append(u.steps, p.hold(GroupNotes, row.Key, row.SHA256, issueID, detail))
			case !known:
				noteReason = ReasonUnmappedEnum
				u.steps = append(u.steps, p.hold(GroupNotes, row.Key, row.SHA256, ReasonUnmappedEnum, "view state "+key(state)))
			case !mapped:
				noteReason = ReasonUnmappedActor
				u.steps = append(u.steps, p.hold(GroupNotes, row.Key, row.SHA256, ReasonUnmappedActor, "author "+key(author)))
			case !row.Row.Has("note"):
				noteReason = ReasonMissingReference
				u.steps = append(u.steps, p.hold(GroupNotes, row.Key, row.SHA256, ReasonMissingReference, "note text is not in the bundle"))
			default:
				id, _ := row.Row.Int("id")
				note := Note{ID: p.target(GroupNotes, row.Key), IssueID: issueID, LegacyID: id, SourceInstance: p.instance,
					AuthorID: actor, Body: row.Row.Text("note"), Visibility: visible, CreatedAt: epochOf(row.Row, "date_submitted")}
				u.steps = append(u.steps, p.insert(GroupNotes, row, note.ID, func(ctx context.Context, tx pgx.Tx, ports Ports) (string, error) {
					return note.ID, ports.InsertNote(ctx, tx, note)
				}))
			}
		}
		noteID, notePresent := p.isPresent(GroupNotes, row.Key)
		issueID, _ := p.isPresent(GroupIssues, key(issue))
		for _, event := range p.noteEvents[row.Key] {
			if s, ok := p.classify(GroupHistory, event); ok {
				u.steps = append(u.steps, s)
				continue
			}
			if !notePresent {
				reason := noteReason
				if reason == "" {
					reason = ReasonMissingReference
				}
				u.steps = append(u.steps, p.hold(GroupHistory, event.Key, event.SHA256, reason, "note "+row.Key+" is held"))
				continue
			}
			code, _ := event.Row.Int("type")
			eventType, _ := HistoryEventType(code)
			user, _ := event.Row.Int("user_id")
			actor, _ := p.actor(user)
			note := noteID
			activity := HistoryEvent{IssueID: issueID, NoteID: &note, ActorID: actor, EventType: eventType, CreatedAt: epochOf(event.Row, "date_modified")}
			if placeHistory(code, "") == historyFile {
				u.steps = append(u.steps, p.insert(GroupHistory, event, "", func(ctx context.Context, tx pgx.Tx, ports Ports) (string, error) {
					id, err := ports.InsertAttachmentActivity(ctx, tx, activity)
					return "attachment_activity:" + strconv.FormatInt(id, 10), err
				}))
				continue
			}
			u.steps = append(u.steps, p.insert(GroupHistory, event, "", func(ctx context.Context, tx pgx.Tx, ports Ports) (string, error) {
				id, err := ports.InsertNoteActivity(ctx, tx, activity)
				return "note_activity:" + strconv.FormatInt(id, 10), err
			}))
		}
		units = append(units, u)
	}
	return units, nil
}

// SR-379 c:5774cc0e relationship types 0 to 4; SR-381 c:5011001a missing ends are held.
func (p *planner) planRelationships() ([]unit, error) {
	var units []unit
	for _, row := range p.bundle.Rows[GroupRelationships] {
		u := unit{group: GroupRelationships, key: row.Key}
		if s, ok := p.classify(GroupRelationships, row); ok {
			units = append(units, unit{group: GroupRelationships, key: row.Key, steps: []step{s}})
			continue
		}
		source, _ := row.Row.Int("source_bug_id")
		destination, _ := row.Row.Int("destination_bug_id")
		kind, _ := row.Row.Int("relationship_type")
		sourceID, sourceDetail, sourceOK := p.issueReason(source)
		targetID, targetDetail, targetOK := p.issueReason(destination)
		switch {
		case source == destination:
			u.steps = append(u.steps, p.hold(GroupRelationships, row.Key, row.SHA256, ReasonSelfRelationship, "an issue cannot relate to itself"))
		case kind < 0 || kind > 4:
			u.steps = append(u.steps, p.hold(GroupRelationships, row.Key, row.SHA256, ReasonUnmappedEnum, "relationship type "+key(kind)))
		case !sourceOK:
			u.steps = append(u.steps, p.hold(GroupRelationships, row.Key, row.SHA256, sourceID, sourceDetail))
		case !targetOK:
			u.steps = append(u.steps, p.hold(GroupRelationships, row.Key, row.SHA256, targetID, targetDetail))
		default:
			relationship := Relationship{SourceIssueID: sourceID, TargetIssueID: targetID, Type: kind}
			target := TargetID(p.instance, GroupRelationships, row.Key)
			u.steps = append(u.steps, p.insert(GroupRelationships, row, target, func(ctx context.Context, tx pgx.Tx, ports Ports) (string, error) {
				return target, ports.InsertRelationship(ctx, tx, relationship)
			}))
		}
		units = append(units, u)
	}
	return units, nil
}

// SR-381 c:7842821f a monitor whose actor is unmapped is held alone.
func (p *planner) planMonitors() ([]unit, error) {
	var units []unit
	for _, row := range p.bundle.Rows[GroupMonitors] {
		u := unit{group: GroupMonitors, key: row.Key}
		if s, ok := p.classify(GroupMonitors, row); ok {
			units = append(units, unit{group: GroupMonitors, key: row.Key, steps: []step{s}})
			continue
		}
		issue, _ := row.Row.Int("bug_id")
		user, _ := row.Row.Int("user_id")
		issueID, detail, ok := p.issueReason(issue)
		actor, mapped := p.actor(user)
		switch {
		case !ok:
			u.steps = append(u.steps, p.hold(GroupMonitors, row.Key, row.SHA256, issueID, detail))
		case !mapped:
			u.steps = append(u.steps, p.hold(GroupMonitors, row.Key, row.SHA256, ReasonUnmappedActor, "monitor "+key(user)+" is not in the actor map"))
		default:
			monitor := Monitor{IssueID: issueID, ActorID: actor}
			target := TargetID(p.instance, GroupMonitors, row.Key)
			u.steps = append(u.steps, p.insert(GroupMonitors, row, target, func(ctx context.Context, tx pgx.Tx, ports Ports) (string, error) {
				return target, ports.InsertMonitor(ctx, tx, monitor)
			}))
		}
		units = append(units, u)
	}
	return units, nil
}

// SR-381 c:a682d130 an attachment loads only when its bytes match the manifest.
func (p *planner) planAttachments() ([]unit, error) {
	described := map[string]ManifestAttachment{}
	for _, attachment := range p.bundle.Manifest.Attachments {
		described[attachment.Key] = attachment
	}
	outside := map[string]bool{}
	for _, exception := range p.bundle.Manifest.Exceptions {
		if exception.Group == GroupAttachments {
			outside[exception.Key] = true
		}
	}
	var units []unit
	for _, row := range p.bundle.Rows[GroupAttachments] {
		u := unit{group: GroupAttachments, key: row.Key}
		if s, ok := p.classify(GroupAttachments, row); ok {
			units = append(units, unit{group: GroupAttachments, key: row.Key, steps: []step{s}})
			continue
		}
		issue, _ := row.Row.Int("bug_id")
		noteNumber, _ := row.Row.Int("bugnote_id")
		uploader, _ := row.Row.Int("user_id")
		issueID, detail, ok := p.issueReason(issue)
		var noteID *string
		noteMissing := false
		if noteNumber > 0 {
			if target, present := p.isPresent(GroupNotes, key(noteNumber)); present {
				noteID = &target
			} else {
				noteMissing = true
			}
		}
		actor, mapped := p.actor(uploader)
		meta, hasMeta := described[row.Key]
		switch {
		case !ok:
			u.steps = append(u.steps, p.hold(GroupAttachments, row.Key, row.SHA256, issueID, detail))
		case outside[row.Key]:
			// SR-381 c:5011001a an attachment stored outside the database counts as held.
			u.steps = append(u.steps, p.hold(GroupAttachments, row.Key, row.SHA256, ReasonOutsideDatabase, "legacy bytes are not in the database"))
		case noteMissing:
			u.steps = append(u.steps, p.hold(GroupAttachments, row.Key, row.SHA256, ReasonMissingReference, "note "+key(noteNumber)+" is not loaded"))
		case !mapped:
			u.steps = append(u.steps, p.hold(GroupAttachments, row.Key, row.SHA256, ReasonUnmappedActor, "uploader "+key(uploader)))
		case !hasMeta:
			u.steps = append(u.steps, p.hold(GroupAttachments, row.Key, row.SHA256, ReasonContentMismatch, "the manifest does not describe the bytes"))
		default:
			content, err := os.ReadFile(AttachmentPath(p.bundle.Dir, row.Key))
			sum := sha256.Sum256(content)
			if err != nil || int64(len(content)) != meta.Size || hex.EncodeToString(sum[:]) != meta.SHA256 ||
				meta.Size != mustInt(row.Row, "filesize") {
				u.steps = append(u.steps, p.hold(GroupAttachments, row.Key, row.SHA256, ReasonContentMismatch, "size or SHA-256 differs from the manifest"))
				break
			}
			attachment := Attachment{ID: p.target(GroupAttachments, row.Key), IssueID: issueID, NoteID: noteID, UploaderID: actor,
				Filename: row.Row.Text("filename"), MediaType: row.Row.Text("file_type"), Bytes: bytes.Clone(content),
				SourceInstance: p.instance, SourceFileID: row.Key}
			u.bytes = int64(len(content))
			u.steps = append(u.steps, p.insert(GroupAttachments, row, attachment.ID, func(ctx context.Context, tx pgx.Tx, ports Ports) (string, error) {
				return attachment.ID, ports.InsertAttachment(ctx, tx, attachment)
			}))
		}
		units = append(units, u)
	}
	return units, nil
}

func mustInt(row Row, field string) int64 {
	value, err := row.Int(field)
	if err != nil {
		return -1
	}
	return value
}

func (s step) String() string { return fmt.Sprintf("%s %s", s.group, s.key) }
