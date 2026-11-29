"use strict";
// The 3D view's HTML overlay: the selected unit and its target frames with health and power, the last party chat
// lines and the selected unit's last events. Every piece of text is set with textContent (Core.setText): names come
// from a game server and are never markup. The model half (overlayModel) is pure and the node check runs it.
(function (root) {
  const Core = root.View3DCore || (typeof require !== "undefined" ? require("./core.js") : null);
  const SHOWN = 8; // lines of chat and events the overlay keeps on screen

  function lastLines(list, n) {
    const out = [];
    const src = Array.isArray(list) ? list : [];
    for (let i = Math.max(0, src.length - n); i < src.length; i++) {
      const line = src[i] || {};
      out.push({ kind: line.kind || "", text: Core.cleanText(line.text || "", 200) });
    }
    return out;
  }

  // What the overlay shows for one frame: the selected unit, its target, chat and events. The frames are the only
  // place these two units' health and power are written; every other unit reads on its ground ring. A nil selection
  // falls back to the agent so a fresh page still names someone.
  function overlayModel(answer, selectedId) {
    const units = (answer && answer.units) || [];
    let selected = null, target = null;
    if (selectedId) for (const u of units) if (u.id === selectedId) { selected = u; break; }
    if (!selected) for (const u of units) if (u.kind === "agent") { selected = u; break; }
    if (selected && selected.target) {
      for (const u of units) if (u.id === selected.target) { target = u; break; }
      if (!target) target = { id: selected.target, name: selected.target, kind: "neutral", hp: 0, max_hp: 0 };
    }
    return {
      selected: selected && frameOf(selected), target: target && frameOf(target),
      chat: lastLines(answer && answer.chat, SHOWN), events: lastLines(answer && answer.events, SHOWN),
      notes: ((answer && answer.notes) || []).map((n) => Core.cleanText(n, 200)),
    };
  }

  function frameOf(u) {
    return { name: Core.cleanText(u.name || "?"), kind: u.kind || "neutral", hp: Core.fraction(u.hp, u.max_hp), power: Core.fraction(u.power, u.max_power),
      dead: !!u.dead, hpText: Math.max(0, u.hp || 0) + "/" + Math.max(0, u.max_hp || 0), powerText: Math.max(0, u.power || 0) + "/" + Math.max(0, u.max_power || 0) };
  }

  function el(doc, tag, cls, parent) {
    const e = doc.createElement(tag);
    if (cls) e.className = cls;
    if (parent) parent.appendChild(e);
    return e;
  }

  // A frame block: a name, a health bar and a power bar (the target has no power bar).
  function frameBlock(doc, parent, title) {
    const box = el(doc, "div", "v3d-frame", parent);
    const head = el(doc, "div", "v3d-frame-head", box);
    const name = el(doc, "span", "v3d-name", head);
    el(doc, "span", "v3d-frame-title", head).textContent = title;
    const hpWrap = el(doc, "div", "v3d-bar v3d-hp", box);
    const hp = el(doc, "i", "", hpWrap);
    const powerWrap = el(doc, "div", "v3d-bar v3d-power", box);
    const power = el(doc, "i", "", powerWrap);
    const text = el(doc, "div", "v3d-small muted", box);
    return { box, name, hp, power, powerWrap, text };
  }

  // Build the overlay inside host and return {update(answer, selectedId), host}.
  function createOverlay(doc, host) {
    host.replaceChildren();
    const frames = el(doc, "div", "v3d-frames", host);
    const selected = frameBlock(doc, frames, "selected");
    const target = frameBlock(doc, frames, "target");
    const chatBox = el(doc, "div", "v3d-lines", host);
    el(doc, "div", "v3d-lines-title", chatBox).textContent = "Party chat";
    const chat = el(doc, "ol", "v3d-chat", chatBox);
    const evBox = el(doc, "div", "v3d-lines", host);
    el(doc, "div", "v3d-lines-title", evBox).textContent = "Agent events";
    const events = el(doc, "ol", "v3d-events", evBox);

    function setFrame(b, f) {
      b.box.hidden = !f;
      if (!f) return;
      Core.setText(b.name, f.name);
      b.hp.style.width = Math.round(f.hp * 100) + "%";
      b.power.style.width = Math.round(f.power * 100) + "%";
      b.powerWrap.hidden = b.powerWrap && !f.powerText;
      b.text.textContent = f.hpText + (f.powerText && b === selected ? " · " + f.powerText : "") + (f.dead ? " · dead" : "");
      b.box.className = "v3d-frame v3d-" + f.kind;
    }
    function setLines(list, ol) {
      ol.replaceChildren();
      for (const line of list) {
        const li = el(doc, "li", "v3d-" + (line.kind || "line"), ol);
        li.textContent = line.text; // textContent only: a name with markup stays text
      }
    }
    function update(answer, selectedId) {
      const m = overlayModel(answer, selectedId);
      setFrame(selected, m.selected);
      setFrame(target, m.target);
      setLines(m.chat, chat);
      setLines(m.events, events);
    }
    return { update, host, selected, target, chat, events };
  }

  const api = { overlayModel, createOverlay, SHOWN };
  if (typeof module !== "undefined" && module.exports) module.exports = api; else root.View3DOverlay = api;
})(typeof self !== "undefined" ? self : this);
