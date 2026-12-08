"use strict";

function createEmojiPicker(picker, insert) {
  const categories = picker.querySelector("[data-emoji-categories]");
  const search = picker.querySelector("[data-emoji-search]");
  const variants = picker.querySelector("[data-emoji-variants]");
  const grid = picker.querySelector("[data-emoji-grid]");
  const status = picker.querySelector("[data-emoji-status]");
  const more = picker.querySelector("[data-emoji-more]");
  const pageSize = 120;
  const recentKey = "ems-recent-emoji";
  const recentGroup = "Recent";
  const initialGroup = "Smileys & Emotion";

  const labels = {
    [recentGroup]: ["🕘", "Недавние"],
    [initialGroup]: ["😀", "Эмоции"],
    "People & Body": ["👋", "Люди и жесты"],
    "Component": ["🟤", "Оттенки и компоненты"],
    "Animals & Nature": ["🐱", "Животные и природа"],
    "Food & Drink": ["🍎", "Еда и напитки"],
    "Travel & Places": ["🚕", "Путешествия"],
    "Activities": ["⚽", "Занятия"],
    "Objects": ["💡", "Предметы"],
    "Symbols": ["❤️", "Символы"],
    "Flags": ["🏴", "Флаги"],
  };

  let data;
  let load;
  let selectedGroup = initialGroup;
  let recent = loadRecent();
  let items = [];
  let rendered = 0;
  let available = new Map();

  function loadRecent() {
    try {
      const entries = JSON.parse(localStorage.getItem(recentKey) || "[]");
      if (Array.isArray(entries)) return entries.filter(item => typeof item === "string").slice(0, 24);
    } catch (error) {
      // The picker still works without access to browser storage.
    }
    return [];
  }

  function storeRecent(char) {
    recent = [char, ...recent.filter(item => item !== char)].slice(0, 24);
    try {
      localStorage.setItem(recentKey, JSON.stringify(recent));
    } catch (error) {
      // Keep recent choices in memory when browser storage is disabled.
    }
  }

  function button(label, char) {
    const control = document.createElement("button");
    control.type = "button";
    control.title = label;
    control.setAttribute("aria-label", label);
    control.textContent = char;
    return control;
  }

  function appendPage() {
    const batch = document.createDocumentFragment();
    for (const [char, english, russian] of items.slice(rendered, rendered + pageSize)) {
      const choice = button(russian || english, char);
      choice.dataset.emoji = char;
      batch.append(choice);
    }
    grid.append(batch);
    rendered += pageSize;
    more.hidden = rendered >= items.length;
  }

  function render() {
    const query = search.value.toLowerCase().trim().split(/\s+/).filter(Boolean);
    if (query.length) {
      items = [...available.values()].filter(entry => query.every(term => entry.some(field => field.toLowerCase().includes(term))));
    } else if (selectedGroup === recentGroup) {
      items = recent.map(char => available.get(char)).filter(Boolean);
    } else {
      items = data[selectedGroup] || [];
      if (selectedGroup !== "Component" && !variants.checked) {
        items = items.filter(([char]) => !/[\u{1f3fb}-\u{1f3ff}]/u.test(char));
      }
    }
    for (const control of categories.children) {
      control.setAttribute("aria-pressed", String(control.dataset.group === selectedGroup && !query.length));
    }
    grid.replaceChildren();
    grid.scrollTop = 0;
    rendered = 0;
    status.hidden = items.length > 0;
    status.textContent = selectedGroup === recentGroup && !query.length ? "Здесь появятся выбранные эмодзи." : "Эмодзи не найдены.";
    appendPage();
  }

  picker.addEventListener("toggle", async () => {
    if (!picker.open) return;
    if (!load) {
      load = fetch("/static/emoji-data.json").then(response => {
        if (!response.ok) throw new Error();
        return response.json();
      });
    }
    try {
      const catalog = await load;
      if (!data) {
        data = catalog.groups;
        available = new Map(Object.values(data).flat().map(entry => [entry[0], entry]));
        for (const group of [recentGroup, ...Object.keys(data)]) {
          const [char, label] = labels[group] || ["•", group];
          const control = button(label, char);
          control.dataset.group = group;
          categories.append(control);
        }
      }
      render();
      if (picker.open) search.focus();
    } catch (error) {
      load = undefined;
      status.hidden = false;
      status.textContent = "Не удалось загрузить эмодзи. Откройте панель снова.";
    }
  });
  categories.addEventListener("click", event => {
    const group = event.target.closest("button[data-group]");
    if (!group || !data) return;
    selectedGroup = group.dataset.group;
    search.value = "";
    render();
  });
  search.addEventListener("input", () => { if (data) render(); });
  variants.addEventListener("change", () => { if (data) render(); });
  more.addEventListener("click", appendPage);
  grid.addEventListener("click", event => {
    const choice = event.target.closest("button[data-emoji]");
    if (!choice) return;
    const char = choice.dataset.emoji;
    storeRecent(char);
    picker.open = false;
    insert(char);
  });
  picker.addEventListener("keydown", event => {
    if (event.key === "Enter" && event.target === search) event.preventDefault();
    if (event.key !== "Escape" || !picker.open) return;
    event.preventDefault();
    picker.open = false;
    picker.querySelector("summary").focus();
  });
  document.addEventListener("pointerdown", event => {
    if (picker.open && !picker.contains(event.target)) picker.open = false;
  });
}
