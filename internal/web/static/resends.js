"use strict";

const resendDialog = document.querySelector("#resend-dialog");

if (resendDialog) {
  const menu = document.querySelector("#resend-actions");
  const checkboxes = [...document.querySelectorAll("[data-resend-recipient]")];
  const allOnPage = document.querySelector("[data-resend-all]");
  const start = menu.querySelector("[data-start-resend]");
  const clear = menu.querySelector("[data-clear-resend]");
  const count = menu.querySelector("[data-resend-count]");
  const resendForm = resendDialog.querySelector("form");
  const confirmation = resendDialog.querySelector("[data-policy-confirmation]");
  const summary = resendDialog.querySelector("[data-resend-summary]");
  const feedback = resendDialog.querySelector("[data-resend-feedback]");
  const cancel = resendDialog.querySelector("[data-resend-cancel]");
  const submit = resendForm.querySelector('button[type="submit"]');
  const filter = new URLSearchParams(location.search);
  const key = "ems-resend:" + JSON.stringify([resendForm.action, filter.get("status") || "", filter.get("address") || ""]);
  const limit = 10000;
  let selected = new Map();

  try {
    const saved = JSON.parse(sessionStorage.getItem(key) || "[]");
    selected = new Map(saved.slice(0, limit).filter(([id]) => /^[1-9]\d*$/.test(id)));
  } catch {
    // Selections still work within a page when browser storage is unavailable.
  }

  function refreshSelection() {
    count.textContent = selected.size ? "(" + selected.size + ")" : "";
    start.disabled = clear.disabled = selected.size === 0;
    for (const checkbox of checkboxes) {
      checkbox.checked = selected.has(checkbox.value);
      checkbox.disabled = !checkbox.checked && selected.size >= limit;
    }
    const selectedOnPage = checkboxes.filter(checkbox => checkbox.checked).length;
    if (allOnPage) {
      allOnPage.checked = selectedOnPage > 0 && selectedOnPage === checkboxes.length;
      allOnPage.indeterminate = selectedOnPage > 0 && selectedOnPage < checkboxes.length;
      allOnPage.disabled = !checkboxes.length || (selectedOnPage === 0 && selected.size >= limit);
    }
    try {
      sessionStorage.setItem(key, JSON.stringify([...selected]));
    } catch {
      // The selection remains usable until the next navigation.
    }
  }

  function selectRecipient(checkbox, checked) {
    if (!checked) selected.delete(checkbox.value);
    else if (selected.size < limit) selected.set(checkbox.value, checkbox.dataset.policyRejection === "true");
  }

  for (const checkbox of checkboxes) {
    checkbox.addEventListener("change", () => {
      selectRecipient(checkbox, checkbox.checked);
      refreshSelection();
    });
  }
  allOnPage?.addEventListener("change", () => {
    for (const checkbox of checkboxes) selectRecipient(checkbox, allOnPage.checked);
    refreshSelection();
  });
  clear.addEventListener("click", () => {
    selected.clear();
    refreshSelection();
    menu.open = false;
  });
  start.addEventListener("click", () => {
    menu.open = false;
    summary.textContent = "Выбрано — " + selected.size + ". Письма будут поставлены в отдельную очередь переотправки.";
    confirmation.hidden = ![...selected.values()].includes(true);
    resendForm.elements.confirm_policy.checked = false;
    feedback.hidden = true;
    resendDialog.showModal();
  });
  cancel.addEventListener("click", () => resendDialog.close());
  resendDialog.addEventListener("cancel", event => {
    if (submit.disabled) event.preventDefault();
  });
  resendForm.addEventListener("submit", async event => {
    event.preventDefault();
    if (submit.disabled || !selected.size) return;
    submit.disabled = cancel.disabled = true;
    feedback.hidden = true;
    try {
      const body = new URLSearchParams(new FormData(resendForm));
      for (const id of selected.keys()) body.append("delivery_id", id);
      const response = await fetch(resendForm.action, {method: "POST", body});
      if (!response.ok || response.redirected) throw await responseError(response);
      const result = await response.json();
      if (result.location) {
        selected.clear();
        refreshSelection();
        location.assign(result.location);
      } else {
        feedback.textContent = result.message;
        feedback.hidden = false;
      }
    } catch (error) {
      feedback.textContent = error.message;
      feedback.hidden = false;
    } finally {
      submit.disabled = cancel.disabled = false;
    }
  });
  menu.hidden = false;
  refreshSelection();
}
