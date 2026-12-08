function createRichEditor(form, convert, showError) {
  const source = form.elements.body;
  const format = form.elements.format;
  const visual = form.elements.visual_editor;
  const toolbar = document.querySelector("#format-toolbar");
  const button = document.querySelector("#visual-mode");
  const editable = document.querySelector("#rich-body");
  const group = button.closest("fieldset");
  let current = format.value;
  let previousMarkdown;
  let selection;
  let changing = false;
  let active = false;

  function notify() {
    source.dispatchEvent(new Event("input", { bubbles: true }));
  }

  function synchronize() {
    source.value = editable.innerHTML === "<br>" ? "" : editable.innerHTML;
    notify();
  }

  function setMode(target, visualMode) {
    active = visualMode;
    current = format.value = target;
    visual.value = active ? "on" : "";
    source.hidden = active;
    editable.hidden = toolbar.hidden = !active;
    group.classList.toggle("visual-mode", active);
    button.setAttribute("aria-pressed", String(active));
    button.disabled = form.elements.templated.checked;
    if (active) {
      selection = null;
      editable.innerHTML = source.value;
    }
    notify();
  }

  async function changeMode(target, visualMode) {
    format.value = current;
    if (changing || (visualMode && form.elements.templated.checked) || (current === target && visualMode === active)) return;
    let next = source.value;
    const original = next;
    const sameMarkdown = previousMarkdown?.html === next;
    const templated = form.elements.templated.checked;
    if (target === "markdown" && current === "html" && next.trim() && !templated && !sameMarkdown &&
        !window.confirm("Преобразовать письмо в Markdown? Шрифты, цвета и выравнивание будут сброшены.")) {
      return;
    }
    changing = true;
    try {
      if (next.trim() && !templated && (target !== current || visualMode)) {
        next = target === "markdown" && sameMarkdown
          ? previousMarkdown.body
          : await convert(current, target, next);
      }
      if (source.value !== original || form.elements.templated.checked !== templated) return;
      if (current === "markdown" && target === "html" && !templated) {
        previousMarkdown = { body: original, html: next };
      }
      source.value = next;
      setMode(target, visualMode);
    } catch (error) {
      showError(error.message);
    } finally {
      changing = false;
    }
  }

  function savedSelection() {
    const currentSelection = window.getSelection();
    if (currentSelection.rangeCount && editable.contains(currentSelection.anchorNode) && editable.contains(currentSelection.focusNode)) {
      selection = currentSelection.getRangeAt(0).cloneRange();
      for (const control of toolbar.querySelectorAll("button[aria-pressed]")) {
        control.setAttribute("aria-pressed", String(document.queryCommandState(control.dataset.command)));
      }
    }
  }

  function command(name, value = null) {
    if (!active) return;
    const range = selection;
    editable.focus();
    const currentSelection = window.getSelection();
    currentSelection.removeAllRanges();
    if (range && editable.contains(range.startContainer) && editable.contains(range.endContainer)) {
      currentSelection.addRange(range);
    } else {
      currentSelection.selectAllChildren(editable);
      currentSelection.collapseToEnd();
    }
    document.execCommand("styleWithCSS", false, true);
    document.execCommand(name, false, value);
    synchronize();
    savedSelection();
  }

  button.hidden = false;
  button.disabled = form.elements.templated.checked;
  button.addEventListener("click", () => changeMode("html", true));
  for (const input of format) {
    input.addEventListener("change", () => changeMode(input.value, false));
  }
  form.elements.templated.addEventListener("change", () => {
    if (active && form.elements.templated.checked) setMode("html", false);
    button.disabled = form.elements.templated.checked;
    if (button.disabled) button.title = "Шаблоны редактируются в исходном коде";
    else button.removeAttribute("title");
  });
  document.addEventListener("selectionchange", () => { if (active) savedSelection(); });
  editable.addEventListener("input", synchronize);
  editable.addEventListener("drop", event => event.preventDefault());
  toolbar.addEventListener("mousedown", event => {
    if (event.target.closest("button")) event.preventDefault();
  });
  toolbar.addEventListener("click", event => {
    const control = event.target.closest("button[data-command]");
    if (!control) return;
    const name = control.dataset.command;
    if (name !== "createLink") {
      command(name);
      return;
    }
    const value = window.prompt("Адрес ссылки", "https://");
    if (!value) return;
    try {
      const url = new URL(value.trim());
      if (!["https:", "http:", "mailto:"].includes(url.protocol)) throw new Error();
      if (selection?.collapsed !== false) {
        const link = document.createElement("a");
        link.href = url.href;
        link.textContent = url.href;
        command("insertHTML", link.outerHTML);
      } else {
        command("createLink", url.href);
      }
    } catch {
      showError("Введите адрес со схемой HTTPS, HTTP или mailto.");
    }
  });
  toolbar.addEventListener("change", event => {
    const name = event.target.dataset.command;
    if (!name) return;
    if (name === "align") command(event.target.value);
    else command(name, event.target.value);
  });

  if (visual.value === "on" && !form.elements.templated.checked) changeMode("html", true);

  return {
    active: () => active,
    changing: () => changing,
    editable,
    text: value => command("insertText", value),
    html: value => command("insertHTML", value),
    removeImage(url) {
      for (const image of editable.querySelectorAll("img")) {
        if (image.getAttribute("src") === url) image.remove();
      }
      synchronize();
    },
  };
}
