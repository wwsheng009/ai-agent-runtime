// 管理面事件流与节点会话面板的流独立，生命周期跟随登录态。
import { S, G } from "./runtime.js?v=106";

Object.assign(G, {
  subscribeEvents: subscribeEvents,
  unsubscribeEvents: unsubscribeEvents,
});

var feed = null;
var dropped = false;

function setConnBanner(lost) {
  S.el("conn-banner").hidden = !lost;
  S.el("conn-chip").classList.toggle("conn-lost", lost);
}

function unsubscribeEvents() {
  if (feed) { feed.close(); feed = null; }
  S.eventsSubscribed = false;
  S.lastEventAt = 0;
  dropped = false;
  setConnBanner(false);
}

function subscribeEvents() {
  if (feed || !S.authedState || typeof EventSource !== "function") { return; }
  var source = new EventSource("/api/events");
  feed = source;
  S.eventsSubscribed = true;
  source.addEventListener("open", function () {
    if (source !== feed) { return; }
    S.lastEventAt = Date.now();
    setConnBanner(false);
    if (dropped) { dropped = false; G.loadNodes(); }
  });
  source.addEventListener("error", function () {
    if (source !== feed) { return; }
    dropped = true;
    setConnBanner(true);
    G.authHeartbeat();
  });
  function listen(name, handle) {
    source.addEventListener(name, function (event) {
      if (source !== feed) { return; }
      var payload;
      try { payload = JSON.parse(event.data); } catch (err) { return; }
      S.lastEventAt = Date.now();
      if (payload) { handle(payload); }
    });
  }
  listen("nodes", function (payload) {
    if (!Array.isArray(payload.nodes)) { return; }
    G.acceptSnapshot(payload.nodes);
    if (G.currentView() === "mcp") { G.loadMounts(); }
    if (G.currentView() === "logs") { G.loadMounts().then(G.populateLogSlugOptions); }
  });
  listen("session", function (payload) { G.patchSession(payload.node_id, payload.session); });
  listen("session-event", G.pushStripEvent);
}
