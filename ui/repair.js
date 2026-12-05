// Kept outside #app: live dashboard snapshots must not replace the dialog,
// interrupt typing in the IP field or move keyboard focus every second.
(() => {
  const activePhases = new Set(["checking", "waiting", "verifying", "cancelling"]);
  const dialog = document.createElement("dialog");
  dialog.className = "repair-dialog";
  dialog.setAttribute("aria-labelledby", "repair-title");
  dialog.setAttribute("aria-describedby", "repair-intro");
  dialog.innerHTML = `
    <form id="repair-form">
      <div class="repair-eyebrow">Hue Bridge Pro</div>
      <h2 id="repair-title">Restore your connection</h2>
      <p id="repair-intro">Pair this bridge again after a certificate change or connection problem. Your TV pairing and light assignments stay in place.</p>
      <label for="repair-host">Bridge IP address</label>
      <input id="repair-host" name="host" inputmode="decimal" autocomplete="off" spellcheck="false" required aria-describedby="repair-host-help" placeholder="192.168.1.135">
      <p class="repair-help" id="repair-host-help">Find this address in the Hue app. relume-tv connects directly to it, even when automatic discovery is unavailable.</p>
      <ol class="repair-steps" aria-label="Repair progress">
        <li data-phase="checking"><span>1</span>Check bridge</li>
        <li data-phase="waiting"><span>2</span>Press link button</li>
        <li data-phase="verifying"><span>3</span>Verify connection</li>
      </ol>
      <div id="repair-status" class="repair-status" role="status" aria-live="polite" aria-atomic="true">
        <strong id="repair-heading">Ready when you are</strong>
        <p id="repair-message">Keep your bridge within reach. We will ask you to briefly press its link button.</p>
      </div>
      <p id="repair-certificate" class="repair-certificate" hidden>The bridge certificate has changed. Its new certificate will be saved after pairing succeeds.</p>
      <p id="repair-countdown" class="repair-help"></p>
      <p class="repair-preserved">Your current pairing is kept until the new connection is verified and saved.</p>
      <div class="repair-actions">
        <button id="repair-secondary" type="button">Close</button>
        <button id="repair-start" type="submit" class="repair-primary">Pair bridge again</button>
      </div>
    </form>`;
  document.body.append(dialog);
  const $ = (id) => dialog.querySelector(`#${id}`);
  const host = $("repair-host");
  const primary = $("repair-start");
  const secondary = $("repair-secondary");
  let state = { phase: "idle" };
  let busy = false;
  let edited = false;
  let epoch = 0;
  let polling = false;
  let timer;

  function paint() {
    const active = activePhases.has(state.phase);
    const headings = {
      idle: "Ready when you are", checking: "Checking your bridge…",
      waiting: "Press the bridge link button now", verifying: "Verifying the new connection…",
      cancelling: "Cancelling…", cancelled: "Repair cancelled",
      failed: "Connection needs attention", succeeded: "Connection restored",
    };
    $("repair-heading").textContent = headings[state.phase] || "Checking status…";
    $("repair-message").textContent = state.message || "Keep your bridge within reach. We will ask you to briefly press its link button.";
    dialog.dataset.phase = state.phase;
    host.disabled = busy || active;
    if (state.host && (!edited || active)) host.value = state.host;
    primary.hidden = active || state.phase === "succeeded";
    primary.disabled = busy;
    primary.textContent = ["failed", "cancelled"].includes(state.phase) ? "Try again" : "Pair bridge again";
    secondary.textContent = active ? "Cancel repair" : "Close";
    secondary.disabled = busy || state.phase === "cancelling";
    $("repair-certificate").hidden = !state.certificateChanged;
    $("repair-status")?.setAttribute("aria-busy", String(busy));
    const index = ["checking", "waiting", "verifying"].indexOf(state.phase);
    dialog.querySelectorAll(".repair-steps li").forEach((step, i) => {
      if (i === index) step.setAttribute("aria-current", "step");
      else step.removeAttribute("aria-current");
      step.classList.toggle("done", state.phase === "succeeded" || (index >= 0 && i < index));
    });
    const seconds = state.deadline ? Math.max(0, Math.ceil((Date.parse(state.deadline) - Date.now()) / 1000)) : 0;
    $("repair-countdown").textContent = active && state.phase !== "cancelling" ? `Time remaining: ${seconds}s` : "";
  }

  async function request(path, body) {
    const response = await fetch(path, body === undefined ? { cache: "no-store", signal: AbortSignal.timeout(12000) } : {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body),
      signal: AbortSignal.timeout(12000),
    });
    if (!response.ok) {
      // Avoid showing arbitrary response bodies (or credentials) in the dialog.
      if (response.status === 403) throw new Error("Open relume-tv using its configured local name or local IP address, then try again.");
      if (response.status === 409) throw new Error("Another repair or setup is in progress. Checking its status…");
      if (response.status === 400) throw new Error("Check the bridge IP address. Enter a private IPv4 address without a port or URL.");
      throw new Error("Could not contact relume-tv. Check the connection and try again.");
    }
    return response.json();
  }

  async function refresh() {
    if (!dialog.open || busy || polling) return;
    polling = true;
    const stamp = epoch;
    try {
      const current = await request("/api/bridge/repair");
      if (!dialog.open || stamp !== epoch || busy) return;
      state = current;
      paint();
    } catch (error) {
      if (!dialog.open || stamp !== epoch || busy) return;
      $("repair-message").textContent = `${error.message} An already started repair may still be running; its status will refresh automatically.`;
    } finally {
      polling = false;
    }
  }

  document.addEventListener("click", async (event) => {
    if (!event.target.closest?.(".repair-open")) return;
    edited = false;
    state = { phase: "idle" };
    host.value = "";
    dialog.showModal();
    busy = true;
    paint();
    try {
      state = await request("/api/bridge/repair");
    } catch (error) {
      state = { phase: "failed", message: error.message };
    } finally {
      busy = false;
      paint();
      if (!activePhases.has(state.phase)) host.focus();
      timer = setInterval(refresh, 1000);
    }
  });
  host.addEventListener("input", () => { edited = true; });
  $("repair-form").addEventListener("submit", async (event) => {
    event.preventDefault();
    if (busy || activePhases.has(state.phase)) return;
    const address = host.value.trim();
    // The backend independently enforces the same LAN address restriction.
    const parts = address.split(".");
    const octets = parts.map(Number);
    const privateIP = parts.length === 4 && parts.every((p) => /^(0|[1-9]\d{0,2})$/.test(p)) && octets.every((n) => n <= 255) &&
      (octets[0] === 10 || (octets[0] === 172 && octets[1] >= 16 && octets[1] <= 31) || (octets[0] === 192 && octets[1] === 168));
    if (!privateIP) {
      host.setCustomValidity("Enter a private IPv4 address, such as 192.168.1.135.");
      host.reportValidity();
      host.setCustomValidity("");
      return;
    }
    epoch++;
    busy = true;
    paint();
    try {
      state = await request("/api/bridge/repair", { host: address });
    } catch (error) {
      state = { phase: "failed", message: error.message, host: address };
    } finally {
      busy = false;
      paint();
      secondary.focus();
    }
  });
  async function dismiss() {
    if (busy || state.phase === "cancelling") return;
    if (!activePhases.has(state.phase)) {
      dialog.close();
      return;
    }
    epoch++;
    busy = true;
    paint();
    try {
      state = await request("/api/bridge/repair/cancel", { id: state.id });
    } catch (error) {
      state = { ...state, message: `${error.message} Cancellation has not been confirmed.` };
    } finally {
      busy = false;
      paint();
    }
  }
  secondary.addEventListener("click", dismiss);
  dialog.addEventListener("cancel", (event) => { event.preventDefault(); dismiss(); });
  dialog.addEventListener("close", () => {
    clearInterval(timer);
    epoch++;
    document.querySelector(".repair-open")?.focus();
  });
})();
