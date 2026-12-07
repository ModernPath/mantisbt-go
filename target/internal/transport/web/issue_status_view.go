package web

import "mantisbtmodern.local/pilot/internal/issues"

type issueLifecycleView struct {
	Controls *issues.IssueLifecycleControls
	Proof    string
}

const issueLifecycleScript = `<script>
(() => {
  const form = document.getElementById("issue-lifecycle-form");
  if (!form) return;
  const selector = form.querySelector("select");
  const submit = form.querySelector("button[type=submit]");
  const message = form.querySelector("[role=alert]");
  const reload = form.querySelector("[data-reload-lifecycle]");
  submit.disabled = false;
  reload.addEventListener("click", event => {
    event.preventDefault();
    window.location.reload();
  });
  form.addEventListener("submit", async event => {
    event.preventDefault();
    const selected = selector.selectedOptions[0];
    if (!selected?.dataset.action) return;
    submit.disabled = true;
    reload.hidden = true;
    message.textContent = "";
    selector.removeAttribute("aria-invalid");
    const change = {revision: Number(form.dataset.revision), action: selected.dataset.action};
    if (change.action === "change_status") change.status = Number(selected.value);
    try {
      const response = await fetch(form.action, {
        method: "PATCH",
        headers: {"Content-Type": "application/json", "X-Issue-Lifecycle-Proof": form.dataset.proof},
        body: JSON.stringify(change),
      });
      if (response.ok) {
        window.location.reload();
        return;
      }
      if (response.status === 409) {
        message.textContent = "This issue changed. Reload it to view the current actions.";
        reload.hidden = false;
        reload.focus();
      } else {
        message.textContent = "This issue status could not be changed.";
        selector.setAttribute("aria-invalid", "true");
        selector.focus();
      }
    } catch {
      message.textContent = "The outcome could not be confirmed. Reload the issue to check its current status.";
      reload.hidden = false;
      reload.focus();
    } finally {
      submit.disabled = false;
    }
  });
})();
</script>`
