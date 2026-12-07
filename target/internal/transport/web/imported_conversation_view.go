package web

import (
	"time"

	"mantisbtmodern.local/pilot/internal/formatting"
	"mantisbtmodern.local/pilot/internal/issues"
)

type importedConversationView struct {
	Notes      []importedNoteView
	Files      []importedFileView
	Deletions  []issues.ImportedNoteDeletion
	Formatting *formatting.Context
}

type importedNoteView struct {
	ID, Author, Body, Visibility                    string
	CreatedISO, UpdatedISO                          string
	CreatedLabel, UpdatedLabel                      string
	Files                                           []importedFileView
	EditURL, VisibilityURL, DeleteURL, RevisionsURL string
	AttachmentUploadURL                             string
	VisibilityChanges                               []issues.ImportedVisibilityChange
}

type importedFileView struct {
	ID, Name, URL, RemoveURL string
	ByteCount                int
}

func importedConversationFrom(issueID string, conversation issues.ImportedConversation) *importedConversationView {
	view := &importedConversationView{}
	if !issues.ValidID(issueID) {
		return view
	}

	noteFiles := make(map[string][]importedFileView)
	for _, attachment := range conversation.Attachments {
		if !issues.ValidID(attachment.ID) {
			continue
		}
		file := importedFileView{
			ID: attachment.ID, Name: attachment.Name, ByteCount: attachment.ByteCount,
			URL: issueDetailPath + issueID + "/attachments/" + attachment.ID + "/content",
		}
		if attachment.NoteID == "" {
			view.Files = append(view.Files, file)
		} else {
			noteFiles[attachment.NoteID] = append(noteFiles[attachment.NoteID], file)
		}
	}
	const label = "2006-01-02 15:04:05 UTC"
	for _, note := range conversation.Notes {
		created, updated := note.CreatedAt.UTC(), note.UpdatedAt.UTC()
		view.Notes = append(view.Notes, importedNoteView{
			ID: note.ID, Author: note.Author, Body: note.Body, Visibility: note.Visibility, Files: noteFiles[note.ID],
			CreatedISO: created.Format(time.RFC3339), UpdatedISO: updated.Format(time.RFC3339),
			CreatedLabel: created.Format(label), UpdatedLabel: updated.Format(label),
		})
	}
	return view
}

func (v *importedConversationView) attachRemovalPaths(issue string) {
	attach := func(files []importedFileView) {
		for index := range files {
			file := &files[index]
			file.RemoveURL = attachmentRemovePath(issue, file.ID)
		}
	}
	attach(v.Files)
	for _, note := range v.Notes {
		attach(note.Files)
	}
}
