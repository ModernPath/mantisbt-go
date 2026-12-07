package postgres

// VisibleIssueNotes is the Issues-owned projection for SR-128-0. Its caller
// supplies the trusted actor, authorized issue and effective-role SQL aliases.
// An invalid note threshold does not make another actor's private note visible.
const VisibleIssueNotes = `SELECT note.note, note.legacy_note_id, note.author_id` + visibleIssueNotesSource

const visibleIssueNotesSource = `
		FROM issue_notes note
		WHERE note.issue_id=i.id AND (
			note.visibility='public' OR
			(note.visibility='private' AND (note.author_id=$1 OR
				i.read_role >= ` + privateNoteReadThreshold + `))
		)`

const privateNoteReadThreshold = `CASE WHEN note_policy.private_note_threshold IS NULL THEN 55
	WHEN note_policy.private_note_threshold IN (10,25,40,55,70) THEN note_policy.private_note_threshold
	ELSE NULL END`
