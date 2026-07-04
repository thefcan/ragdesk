/* ragdesk embeddable "Ask AI" widget.
 *
 * Usage (all attributes required except data-ai):
 *   <script src="https://ragdesk-web.onrender.com/widget.js" async
 *           data-key="rdw_..." data-api="https://ragdesk-api.onrender.com"
 *           data-ai="https://ragdesk-ai.onrender.com"></script>
 *
 * Security model: the key is a public identifier; the server enforces an
 * exact origin allowlist, rate limits and the workspace quota. Everything
 * this script renders goes through textContent — never innerHTML — so
 * answers cannot inject markup into the host page. All UI lives in a shadow
 * root and cannot collide with host styles.
 */
(function () {
  "use strict";

  var script = document.currentScript;
  if (!script) return;
  var KEY = script.getAttribute("data-key");
  var API = (script.getAttribute("data-api") || "").replace(/\/+$/, "");
  var AI = (script.getAttribute("data-ai") || "").replace(/\/+$/, "");
  if (!KEY || !API) {
    console.warn("[ragdesk] widget needs data-key and data-api attributes");
    return;
  }
  var CONV_STORAGE = "ragdesk:conv:" + KEY;

  var host = document.createElement("div");
  var root = host.attachShadow({ mode: "closed" });
  var style = document.createElement("style");
  style.textContent = [
    ":host{all:initial}",
    "*{box-sizing:border-box;font-family:ui-sans-serif,system-ui,-apple-system,'Segoe UI',Roboto,sans-serif}",
    ".launcher{position:fixed;right:20px;bottom:20px;width:52px;height:52px;border-radius:9999px;border:none;background:#4f46e5;color:#fff;font-size:22px;cursor:pointer;box-shadow:0 8px 24px rgba(79,70,229,.4);z-index:2147483000}",
    ".launcher:hover{background:#4338ca}",
    ".panel{position:fixed;right:20px;bottom:84px;width:360px;max-width:calc(100vw - 24px);height:520px;max-height:calc(100vh - 110px);display:none;flex-direction:column;background:#fff;border:1px solid #e2e8f0;border-radius:16px;box-shadow:0 20px 50px rgba(15,23,42,.25);overflow:hidden;z-index:2147483000}",
    ".panel.open{display:flex}",
    ".head{display:flex;align-items:center;justify-content:space-between;padding:12px 14px;background:#4f46e5;color:#fff}",
    ".head b{font-size:14px;font-weight:600}",
    ".head button{border:none;background:transparent;color:#fff;font-size:18px;cursor:pointer;line-height:1}",
    ".msgs{flex:1;overflow-y:auto;padding:14px;display:flex;flex-direction:column;gap:10px;background:#f8fafc}",
    ".m{max-width:85%;padding:8px 11px;border-radius:12px;font-size:13.5px;line-height:1.45;white-space:pre-wrap;word-wrap:break-word}",
    ".m.u{align-self:flex-end;background:#4f46e5;color:#fff;border-bottom-right-radius:4px}",
    ".m.a{align-self:flex-start;background:#fff;border:1px solid #e2e8f0;color:#0f172a;border-bottom-left-radius:4px}",
    ".m.note{align-self:flex-start;background:transparent;color:#64748b;font-size:12px;padding:0 2px}",
    ".m.err{align-self:flex-start;background:#fef2f2;border:1px solid #fecaca;color:#b91c1c}",
    ".src{margin-top:6px;padding-top:6px;border-top:1px solid #f1f5f9;color:#64748b;font-size:11.5px}",
    "form{display:flex;gap:8px;padding:10px;border-top:1px solid #e2e8f0;background:#fff}",
    "input{flex:1;border:1px solid #cbd5e1;border-radius:10px;padding:9px 11px;font-size:13.5px;outline:none}",
    "input:focus{border-color:#4f46e5}",
    "form button{border:none;background:#4f46e5;color:#fff;border-radius:10px;padding:0 14px;font-size:13.5px;font-weight:600;cursor:pointer}",
    "form button:disabled{opacity:.5;cursor:default}",
    ".brand{text-align:center;font-size:10.5px;color:#94a3b8;padding:0 0 6px;background:#fff}",
  ].join("");

  var launcher = document.createElement("button");
  launcher.className = "launcher";
  launcher.type = "button";
  launcher.setAttribute("aria-label", "Ask AI");
  launcher.textContent = "?";

  var panel = document.createElement("div");
  panel.className = "panel";
  var head = document.createElement("div");
  head.className = "head";
  var title = document.createElement("b");
  title.textContent = "Ask AI";
  var closeBtn = document.createElement("button");
  closeBtn.type = "button";
  closeBtn.setAttribute("aria-label", "Close");
  closeBtn.textContent = "×";
  head.appendChild(title);
  head.appendChild(closeBtn);

  var msgs = document.createElement("div");
  msgs.className = "msgs";
  var form = document.createElement("form");
  var input = document.createElement("input");
  input.placeholder = "Ask a question…";
  input.maxLength = 2000;
  var sendBtn = document.createElement("button");
  sendBtn.type = "submit";
  sendBtn.textContent = "Send";
  form.appendChild(input);
  form.appendChild(sendBtn);
  var brand = document.createElement("div");
  brand.className = "brand";
  brand.textContent = "answers by ragdesk · grounded in this site's docs";

  panel.appendChild(head);
  panel.appendChild(msgs);
  panel.appendChild(form);
  panel.appendChild(brand);
  root.appendChild(style);
  root.appendChild(launcher);
  root.appendChild(panel);
  document.body.appendChild(host);

  function bubble(cls, text) {
    var el = document.createElement("div");
    el.className = "m " + cls;
    el.textContent = text; // never innerHTML: host pages must stay XSS-safe
    msgs.appendChild(el);
    msgs.scrollTop = msgs.scrollHeight;
    return el;
  }

  var streaming = false;
  var wokenOnce = false;

  function wakeAI() {
    // Free-tier hosts only wake for browser-originated requests; warm the
    // model service as soon as the visitor shows intent.
    if (!AI || wokenOnce) return;
    wokenOnce = true;
    try {
      fetch(AI + "/healthz", { mode: "no-cors", cache: "no-store" }).catch(function () {});
    } catch (_) {}
  }

  function open() {
    panel.classList.add("open");
    wakeAI();
    if (!msgs.childElementCount) {
      bubble("note", "Hi! Ask anything about these docs.");
    }
    input.focus();
  }
  function close() {
    panel.classList.remove("open");
  }
  launcher.addEventListener("click", function () {
    panel.classList.contains("open") ? close() : open();
  });
  closeBtn.addEventListener("click", close);

  function send(question) {
    if (streaming || !question.trim()) return;
    streaming = true;
    sendBtn.disabled = true;
    bubble("u", question);
    var answer = bubble("a", "");
    var note = null;
    var gotToken = false;

    var payload = { widget_key: KEY, question: question };
    try {
      var saved = localStorage.getItem(CONV_STORAGE);
      if (saved) payload.conversation_id = saved;
    } catch (_) {}

    fetch(API + "/public/chat", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(payload),
    })
      .then(function (res) {
        if (!res.ok) {
          return res
            .json()
            .catch(function () {
              return {};
            })
            .then(function (data) {
              // A stale conversation id (e.g. deleted by the owner) must not
              // brick the widget: drop it and let the next question restart.
              if (res.status === 404) {
                try {
                  localStorage.removeItem(CONV_STORAGE);
                } catch (_) {}
              }
              throw new Error(data.error || "the assistant is unavailable (" + res.status + ")");
            });
        }
        var reader = res.body.getReader();
        var decoder = new TextDecoder();
        var buf = "";
        function pump() {
          return reader.read().then(function (chunk) {
            if (chunk.done) return;
            buf += decoder.decode(chunk.value, { stream: true });
            var lines = buf.split("\n");
            buf = lines.pop() || "";
            for (var i = 0; i < lines.length; i++) {
              var line = lines[i].trim();
              if (!line) continue;
              var ev;
              try {
                ev = JSON.parse(line);
              } catch (_) {
                continue;
              }
              if (ev.type === "meta" && ev.conversation_id) {
                try {
                  localStorage.setItem(CONV_STORAGE, ev.conversation_id);
                } catch (_) {}
              } else if (ev.type === "status" && ev.content === "waking") {
                if (!note) note = bubble("note", "Waking up the assistant — this can take up to a minute…");
              } else if (ev.type === "token") {
                gotToken = true;
                answer.textContent += ev.content || "";
                msgs.scrollTop = msgs.scrollHeight;
              } else if (ev.type === "sources" && ev.sources && ev.sources.length) {
                var src = document.createElement("div");
                src.className = "src";
                var names = [];
                for (var j = 0; j < ev.sources.length; j++) {
                  names.push("[" + (j + 1) + "] " + (ev.sources[j].title || "document"));
                }
                src.textContent = "Sources: " + names.join("  ");
                answer.appendChild(src);
              } else if (ev.type === "error") {
                throw new Error(ev.content || "the assistant is unavailable");
              }
            }
            return pump();
          });
        }
        return pump();
      })
      .then(function () {
        if (!gotToken) {
          answer.remove();
          bubble("err", "No answer this time — please try rephrasing your question.");
        }
      })
      .catch(function (err) {
        if (!gotToken) answer.remove(); // keep any partial answer that streamed
        bubble("err", String((err && err.message) || err));
      })
      .finally(function () {
        if (note) note.remove();
        streaming = false;
        sendBtn.disabled = false;
        input.focus();
      });
  }

  form.addEventListener("submit", function (e) {
    e.preventDefault();
    var q = input.value;
    input.value = "";
    send(q);
  });
})();
