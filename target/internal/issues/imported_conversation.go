package issues

// ImportedConversation is the Inspector projection for the migration rehearsal.
type ImportedConversation struct {
	Notes             []Note
	Attachments       []ImportedAttachment
	VisibilityChanges []ImportedVisibilityChange
	Deletions         []ImportedNoteDeletion
	RevisionNoteIDs   []string
}

// ImportedNoteDeletion omits the original note data and any child link.
type ImportedNoteDeletion struct {
	Actor   string
	Version int64
}

// ImportedVisibilityChange is metadata for a currently visible note event.
type ImportedVisibilityChange struct {
	NoteID     string
	Actor      string
	Previous   string
	Visibility string
	Version    int64
}

// ImportedAttachment describes an authorized download without loading its bytes.
type ImportedAttachment struct {
	ID        string
	Name      string
	NoteID    string
	ByteCount int
}
