function createRichEditor(form, convert, showError) {
  const source = form.elements.body;
  const format = form.elements.format;
  const visual = form.elements.visual_editor;
  const toolbar = document.querySelector("#format-toolbar");
  const sourceTools = document.querySelector("#html-toolbar");
  const button = document.querySelector("#visual-mode");
  const editable = document.querySelector("#rich-body");
  const group = button.closest("fieldset");
  let current = format.value;
  let previousMarkdown;
  let previousHTML;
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
    sourceTools.hidden = active || target !== "html";
    source.classList.toggle("source-code", target === "html");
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
    const sameHTML = previousHTML?.visual === next;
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
      if (current === "html" && target === "html" && visualMode) {
        previousHTML = { source: original, visual: next };
      } else if (active && target === "html" && sameHTML) {
        next = previousHTML.source;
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
    if (name !== "undo" && name !== "redo") document.execCommand("styleWithCSS", false, true);
    document.execCommand(name, false, value);
    synchronize();
    savedSelection();
  }

  button.hidden = false;
  sourceTools.hidden = current !== "html";
  source.classList.toggle("source-code", current === "html");
  button.disabled = form.elements.templated.checked;
  button.addEventListener("click", () => changeMode("html", true));
  for (const input of format) {
    input.addEventListener("change", () => changeMode(input.value, false));
    input.addEventListener("click", () => {
      if (active && input.value === current) changeMode(input.value, false);
    });
  }
  form.elements.templated.addEventListener("change", () => {
    if (active && form.elements.templated.checked) changeMode("html", false);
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

  const table = '<table class="email-table" cellpadding="8" cellspacing="0" style="border-collapse: collapse;">\n' +
    '  <thead><tr><th>Название</th><th>Значение</th></tr></thead>\n' +
    '  <tbody><tr><td>Пункт</td><td>Описание</td></tr></tbody>\n</table>';
  const stylesheet = '<style>\n  .email-title { color: #233554; font-size: 24px; }\n' +
    '  .email-table { width: 100%; }\n' +
    '  .email-table th, .email-table td { border: 1px solid #d5dce7; padding: 8px; }\n</style>\n';
  const tags = { bold: "strong", italic: "em", heading: "h2" };
  sourceTools.addEventListener("click", event => {
    const control = event.target.closest("button[data-source]");
    if (!control || current !== "html" || active) return;
    let start = source.selectionStart;
    let end = source.selectionEnd;
    let value;
    const action = control.dataset.source;
    if (action === "stylesheet") {
      const endOfHead = source.value.search(/<\/head\s*>/i);
      start = end = Math.max(0, endOfHead);
      value = stylesheet;
    } else if (action === "table") {
      value = table;
    } else {
      const tag = tags[action];
      const text = source.value.slice(start, end) || (action === "heading" ? "Заголовок" : "Текст");
      const attrs = action === "heading" ? ' class="email-title"' : "";
      value = "<" + tag + attrs + ">" + text + "</" + tag + ">";
    }
    source.focus();
    source.setSelectionRange(start, end);
    if (!document.execCommand("insertText", false, value)) {
      source.setRangeText(value, start, end, "end");
      notify();
    }
  });

  if (visual.value === "on" && !form.elements.templated.checked) changeMode("html", true);

  return {
    active: () => active,
    changing: () => changing,
    editable,
    loadHTML(html) {
      previousMarkdown = previousHTML = undefined;
      form.elements.templated.checked = false;
      source.value = html;
      setMode("html", true);
      button.removeAttribute("title");
    },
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
