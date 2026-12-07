package web

import (
	"bytes"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"

	"mantisbtmodern.local/pilot/internal/issues"
)

const attachmentPickerTemplate = `{{define "attachment-picker"}}{{if .}}
<fieldset data-attachment-picker data-max-file-bytes="{{.Limits.FileBytes}}" data-max-files="{{.Limits.Files}}" data-allowed="{{range .Allow}}{{.}} {{end}}" data-denied="{{range .Deny}}{{.}} {{end}}">
<legend>Attachments</legend>
<label>Attach files <input name="files" type="file" multiple{{if .Allow}} accept="{{range $index, $extension := .Allow}}{{if $index}},{{end}}.{{$extension}}{{end}}"{{end}}></label>
<p>Up to {{.Limits.Files}} files, {{.Limits.FileBytes}} bytes per file.</p>
<p data-attachment-feedback role="status" aria-live="polite"></p>
<ul data-attachment-selection></ul>
</fieldset>{{end}}{{end}}
{{define "attachment-picker-script"}}<script>
if (typeof DataTransfer === "function") {
  for (const picker of document.querySelectorAll("[data-attachment-picker]")) {
    const input = picker.querySelector('input[type="file"]');
    const feedback = picker.querySelector("[data-attachment-feedback]");
    const list = picker.querySelector("[data-attachment-selection]");
    const allowed = picker.dataset.allowed.trim().split(/\s+/).filter(Boolean);
    const denied = picker.dataset.denied.trim().split(/\s+/).filter(Boolean);
    let selected = [];
    function render() {
      const transfer = new DataTransfer();
      list.replaceChildren();
      for (const file of selected) {
        transfer.items.add(file);
        const row = document.createElement("li");
        row.textContent = file.name;
        list.append(row);
      }
      input.files = transfer.files;
    }
    function select(files) {
      const names = new Set();
      for (const file of files) {
        const name = file.name.toLowerCase();
        const extension = name.lastIndexOf(".") > 0 ? name.slice(name.lastIndexOf(".") + 1) : "";
        if (file.size > Number(picker.dataset.maxFileBytes) || denied.includes(extension) ||
            (allowed.length && !allowed.includes(extension)) || names.has(name)) {
          feedback.textContent = "File selection exceeds the size limit, repeats a filename, or uses a type that is not allowed.";
          render();
          return;
        }
        names.add(name);
      }
      if (files.length > Number(picker.dataset.maxFiles)) {
        feedback.textContent = "Too many files selected.";
      } else {
        selected = files;
        feedback.textContent = "";
      }
      render();
    }
    input.addEventListener("change", () => select(Array.from(input.files)));
    picker.addEventListener("dragover", event => event.preventDefault());
    picker.addEventListener("drop", event => {
      event.preventDefault();
      select(selected.concat(Array.from(event.dataTransfer.files)));
    });
    picker.addEventListener("paste", event => {
      const files = Array.from(event.clipboardData.files);
      if (!files.length) return;
      event.preventDefault();
      select(selected.concat(files));
    });
  }
}
</script>{{end}}`

func readParentAttachmentMultipart(w http.ResponseWriter, r *http.Request, scalarBytes int64, scalarParts int) (url.Values, issues.ParentAttachmentBatch, int) {
	var batch issues.ParentAttachmentBatch
	boundary, ok := attachmentMultipartBoundary(r)
	if !ok {
		return nil, batch, http.StatusUnsupportedMediaType
	}
	if r.Body == nil {
		return nil, batch, http.StatusBadRequest
	}
	const maxBody = 64 << 20
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, batch, http.StatusRequestEntityTooLarge
		}
		return nil, batch, http.StatusBadRequest
	}
	if status := attachmentFramingStatus(body, boundary, maxBody/issues.AttachmentUploadPartBytes); status != 0 {
		return nil, batch, status
	}
	batch.EnvelopeBytes = int64(len(body))
	form := make(url.Values, scalarParts)
	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	emptyPicker := false
	for {
		part, err := reader.NextRawPart()
		if errors.Is(err, io.EOF) {
			return form, batch, 0
		}
		if err != nil {
			return nil, batch, http.StatusBadRequest
		}
		name, filename, file, valid := attachmentPartDisposition(part)
		if !valid || file != (name == "files") {
			return nil, batch, http.StatusBadRequest
		}
		if !file {
			if _, duplicate := form[name]; duplicate || len(form) >= scalarParts {
				return nil, batch, http.StatusBadRequest
			}
			data, err := io.ReadAll(io.LimitReader(part, scalarBytes+1))
			if err != nil {
				return nil, batch, http.StatusBadRequest
			}
			scalarBytes -= int64(len(data))
			if scalarBytes < 0 {
				return nil, batch, http.StatusRequestEntityTooLarge
			}
			form.Set(name, string(data))
			continue
		}
		data, err := io.ReadAll(part)
		if err != nil || emptyPicker {
			return nil, batch, http.StatusBadRequest
		}
		if filename == "" {
			if len(data) != 0 || len(batch.Files) != 0 {
				return nil, batch, http.StatusBadRequest
			}
			emptyPicker = true
			continue
		}
		batch.Files = append(batch.Files, issues.IncomingAttachment{Filename: filename, Bytes: data})
	}
}
