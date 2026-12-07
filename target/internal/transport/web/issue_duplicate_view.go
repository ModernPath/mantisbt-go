package web

type issueDuplicateView struct {
	Revision    int64
	Path, Proof string
}

const issueDuplicateScript = `<script>
(() => {
  const form = document.getElementById("issue-duplicate-form");
  if (!form) return;
  const original = form.elements.namedItem("original_id");
  const button = form.querySelector("button[type=submit]");
  const error = form.querySelector("[role=alert]");
  const reload = form.querySelector("[data-reload-duplicate]");
  button.disabled = false;
  reload.addEventListener("click", event => {
    event.preventDefault();
    window.location.reload();
  });
  form.addEventListener("submit", async event => {
    event.preventDefault();
    button.disabled = true;
    reload.hidden = true;
    error.textContent = "";
    original.removeAttribute("aria-invalid");
    try {
      const response = await fetch(form.action, {
        method: "POST",
        headers: {"Content-Type": "application/json", "X-Issue-Duplicate-Proof": form.dataset.proof},
        body: JSON.stringify({original_id: original.value.trim(), revision: Number(form.dataset.revision)}),
      });
      if (response.ok) {
        window.location.reload();
      } else if (response.status === 409) {
        error.textContent = "This issue changed. Reload it to view the current actions.";
        reload.hidden = false;
        reload.focus();
      } else {
        error.textContent = "The issue could not be resolved as a duplicate.";
        original.setAttribute("aria-invalid", "true");
        original.focus();
      }
    } catch {
      error.textContent = "The outcome could not be confirmed. Reload the issue to check its current status.";
      reload.hidden = false;
      reload.focus();
    } finally {
      button.disabled = false;
    }
  });
})();
</script>`
