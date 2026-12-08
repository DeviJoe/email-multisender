"use strict";

function createEditorFonts(csrf, showError) {
  const picker = document.querySelector("#editor-font");
  const group = document.querySelector("#custom-font-options");
  const upload = document.querySelector("#choose-font");
  const input = document.querySelector("#editor-font-file");
  const status = document.querySelector("#font-feedback");
  const maxBytes = 2 * 1024 * 1024;
  const available = new Set();

  function add(font) {
    if (available.has(font.id)) return;
    const family = "ems-font-" + font.id;
    document.fonts.add(new FontFace(family, `url("/fonts/file/${font.id}")`));
    const option = document.createElement("option");
    option.value = family + ", Arial, sans-serif";
    option.textContent = font.name;
    group.append(option);
    group.hidden = false;
    available.add(font.id);
  }

  fetch("/fonts")
    .then(async response => {
      if (!response.ok || response.redirected) throw await responseError(response);
      const fonts = await response.json();
      fonts.forEach(add);
    })
    .catch(error => showError(error.message));

  upload.addEventListener("click", () => input.click());
  input.addEventListener("change", async () => {
    const file = input.files[0];
    if (!file) return;
    input.value = "";
    status.hidden = true;
    if (file.size > maxBytes) {
      showError("Размер файла шрифта должен быть до 2 МиБ.");
      return;
    }
    upload.disabled = true;
    try {
      const check = new FontFace("ems-upload-check", await file.arrayBuffer());
      try {
        await check.load();
      } catch {
        throw new Error("Не удалось прочитать шрифт. Выберите файл WOFF2, WOFF, TTF или OTF.");
      }
      const body = new FormData();
      body.append("font", file);
      const response = await fetch("/fonts", { method: "POST", headers: { "X-CSRF-Token": csrf }, body });
      if (!response.ok || response.redirected) throw await responseError(response);
      const font = await response.json();
      add(font);
      picker.value = "ems-font-" + font.id + ", Arial, sans-serif";
      picker.dispatchEvent(new Event("change", { bubbles: true }));
      status.textContent = "Шрифт «" + font.name + "» добавлен.";
      status.hidden = false;
    } catch (error) {
      showError(error.message);
    } finally {
      upload.disabled = false;
    }
  });
}
