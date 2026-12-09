"use strict";

for (const link of document.querySelectorAll("[data-history-disclosure]")) {
  const rows = document.getElementById(link.dataset.historyDisclosure);
  link.setAttribute("role", "button");
  link.setAttribute("aria-controls", rows.id);
  link.setAttribute("aria-expanded", "false");
  link.addEventListener("keydown", event => {
    if (event.key === " ") {
      event.preventDefault();
      link.click();
    }
  });
  link.addEventListener("click", async event => {
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    if (link.hasAttribute("aria-busy")) return;
    if (!rows.hidden || rows.childElementCount) {
      rows.hidden = !rows.hidden;
      link.setAttribute("aria-expanded", String(!rows.hidden));
      return;
    }

    link.setAttribute("aria-busy", "true");
    try {
      const response = await fetch(link.href);
      if (!response.ok || response.redirected) throw new Error("History unavailable");
      const documentFragment = new DOMParser().parseFromString(await response.text(), "text/html");
      const members = documentFragment.querySelector("[data-history-members]");
      if (!members) throw new Error("History group is empty");
      rows.replaceChildren(...members.children);
      if (documentFragment.querySelector(".pager [rel='next']")) {
        const cell = rows.insertRow().insertCell();
        cell.colSpan = 6;
        const more = document.createElement("a");
        more.href = link.href;
        more.textContent = "Смотреть все отправки";
        cell.append(more);
      }
      rows.hidden = false;
      link.setAttribute("aria-expanded", "true");
    } catch {
      location.assign(link.href);
    } finally {
      link.removeAttribute("aria-busy");
    }
  });
}
