"use strict";

for (const plot of document.querySelectorAll("[data-statistics-plot]")) {
  const canvas = plot.querySelector("canvas");
  const ctx = canvas.getContext("2d");
  if (!ctx) continue;
  const buttons = [...plot.querySelectorAll("[data-color]")];
  const rows = [...plot.querySelectorAll("tbody tr")].map(row => ({
    date: row.cells[0].textContent,
    counts: [...row.cells].slice(1).map(cell => Number(cell.textContent)),
  }));
  const detail = plot.querySelector(".statistics-chart-value");
  let selected = -1;
  let axis = {left: 0, right: 0};

  function draw() {
    const width = canvas.clientWidth;
    const height = canvas.clientHeight;
    if (width <= 0 || height <= 0) return;
    const scale = window.devicePixelRatio || 1;
    canvas.width = width * scale;
    canvas.height = height * scale;
    ctx.scale(scale, scale);

    const styles = getComputedStyle(document.documentElement);
    const line = styles.getPropertyValue("--line");
    const muted = styles.getPropertyValue("--muted");
    const active = buttons.map(button => button.getAttribute("aria-pressed") === "true");
    const largest = Math.max(0, ...rows.flatMap(row => row.counts.filter((_, index) => active[index])));
    const step = Math.max(1, Math.ceil(largest / 4));
    const top = 14;
    const bottom = height - 23;
    const formatter = new Intl.NumberFormat("ru");
    ctx.font = "11px system-ui";
    const left = Math.ceil(ctx.measureText(formatter.format(step * 4)).width) + 10;
    const right = width - 18;
    axis = {left, right};
    const xpos = index => rows.length === 1 ? (left + right) / 2 : left + (right - left) * index / (rows.length - 1);
    const ypos = value => bottom - (bottom - top) * value / (step * 4);

    ctx.fillStyle = muted;
    ctx.strokeStyle = line;
    ctx.textAlign = "right";
    ctx.textBaseline = "middle";
    for (let index = 0; index <= 4; index++) {
      const rowY = ypos(step * index);
      ctx.beginPath();
      ctx.moveTo(left, rowY);
      ctx.lineTo(right, rowY);
      ctx.stroke();
      ctx.fillText(formatter.format(step * index), left - 6, rowY);
    }
    ctx.textAlign = "center";
    for (let index = 0; index < rows.length; index++) {
      const stride = Math.max(1, Math.ceil(rows.length / Math.max(1, Math.floor((right - left) / 46))));
      const regularTick = index % stride === 0 && (rows.length - 1 - index >= stride || index === 0);
      if (regularTick || index === rows.length - 1) {
        ctx.fillText(rows[index].date, xpos(index), height - 8);
      }
    }

    buttons.forEach((button, series) => {
      if (!active[series]) return;
      ctx.strokeStyle = ctx.fillStyle = button.dataset.color;
      ctx.lineWidth = 2;
      ctx.beginPath();
      rows.forEach((row, index) => {
        if (index === 0) ctx.moveTo(xpos(index), ypos(row.counts[series]));
        else ctx.lineTo(xpos(index), ypos(row.counts[series]));
      });
      ctx.stroke();
      const marker = selected >= 0 ? selected : rows.length === 1 ? 0 : -1;
      if (marker >= 0) {
        ctx.beginPath();
        ctx.arc(xpos(marker), ypos(rows[marker].counts[series]), 3.5, 0, Math.PI * 2);
        ctx.fill();
      }
    });
    if (selected < 0) {
      detail.textContent = "";
      return;
    }
    const row = rows[selected];
    const values = buttons.flatMap((button, index) => active[index] ? [button.textContent.trim() + " " + formatter.format(row.counts[index])] : []);
    detail.textContent = [row.date, ...values].join(" · ");
  }

  buttons.forEach(button => {
    button.firstElementChild.style.backgroundColor = button.dataset.color;
    button.addEventListener("click", () => {
      button.setAttribute("aria-pressed", String(button.getAttribute("aria-pressed") !== "true"));
      draw();
    });
  });
  canvas.addEventListener("pointermove", event => {
    const rect = canvas.getBoundingClientRect();
    const relative = (event.clientX - rect.left - axis.left) / Math.max(1, axis.right - axis.left);
    const index = Math.max(0, Math.min(rows.length - 1, Math.round(relative * (rows.length - 1))));
    if (index !== selected) {
      selected = index;
      draw();
    }
  });
  canvas.addEventListener("pointerleave", () => {
    selected = -1;
    draw();
  });
  plot.querySelector(".statistics-legend").hidden = false;
  plot.querySelector(".statistics-chart-data").open = false;
  canvas.hidden = false;
  new ResizeObserver(draw).observe(canvas);
  new MutationObserver(draw).observe(document.documentElement, {attributes: true, attributeFilter: ["data-theme"]});
  draw();
}
