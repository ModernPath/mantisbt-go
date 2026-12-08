package web

import "mantisbtmodern.local/pilot/internal/projects"

type issueMoveView struct {
	Revision     int64
	Proof        string
	Path         string
	Destinations []projects.Project
}

const issueMoveScript = `<script>
(() => {
  const form = document.getElementById("issue-move-form");
  if (!form) return;
  const select = form.querySelector("select[name=destination_project_id]");
  const note = form.querySelector("textarea[name=note]");
  const submit = form.querySelector("button[type=submit]");
  const message = form.querySelector("[role=alert]");
  const reload = form.querySelector("[data-reload-move]");
  submit.disabled = false;
  if (reload) {
    reload.addEventListener("click", event => {
      event.preventDefault();
      window.location.reload();
    });
  }
  form.addEventListener("submit", async event => {
    event.preventDefault();
    if (!select.value) return;
    submit.disabled = true;
    if (reload) reload.hidden = true;
    message.textContent = "";
    const payload = {destination_project_id: select.value, revision: Number(form.dataset.revision)};
    if (note && note.value.trim() !== "") payload.note = note.value;
    try {
      const response = await fetch(form.action, {
        method: "POST",
        headers: {"Content-Type": "application/json", "X-Issue-Move-Proof": form.dataset.proof},
        body: JSON.stringify(payload),
      });
      if (response.ok) {
        const body = await response.json().catch(() => null);
        if (body && body.project_id) {
          window.location.assign("/workspace?project=" + encodeURIComponent(body.project_id) + "&issue=" + encodeURIComponent(body.issue_id));
        } else {
          window.location.reload();
        }
        return;
      }
      if (response.status === 409) {
        message.textContent = "This issue changed. Reload it before moving.";
        if (reload) { reload.hidden = false; reload.focus(); }
      } else {
        message.textContent = "This issue could not be moved to the selected project.";
      }
    } catch {
      message.textContent = "The move could not be confirmed. Reload the issue to check its current project.";
    } finally {
      submit.disabled = false;
    }
  });
})();
</script>`
