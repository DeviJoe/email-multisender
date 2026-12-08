(() => {
  const key = "email-multisender-theme";
  const root = document.documentElement;
  const buttons = () => document.querySelectorAll("[data-theme-toggle]");

  function apply(theme) {
    root.dataset.theme = theme === "dark" ? "dark" : "light";
    for (const button of buttons()) {
      button.setAttribute("aria-pressed", String(root.dataset.theme === "dark"));
    }
  }

  function restore() {
    try {
      apply(localStorage.getItem(key));
    } catch {
      apply(root.dataset.theme);
    }
  }

  restore();
  document.addEventListener("DOMContentLoaded", () => {
    apply(root.dataset.theme);
    for (const button of buttons()) {
      button.addEventListener("click", () => {
        const theme = root.dataset.theme === "dark" ? "light" : "dark";
        apply(theme);
        try {
          localStorage.setItem(key, theme);
        } catch {
          // The switch remains usable when the browser restricts storage.
        }
      });
    }
  });
  window.addEventListener("pageshow", restore);
  window.addEventListener("storage", (event) => {
    if (event.key === key || event.key === null) restore();
  });
})();
