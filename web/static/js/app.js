// Ask for confirmation before destructive actions (forms opt in with a
// data-confirm attribute holding the question), and stop uploads of files
// already known to exceed the size limit.
document.addEventListener("submit", (event) => {
    const form = event.target;
    if (!(form instanceof HTMLFormElement)) return;
    const oversized = form.querySelector('input[type="file"][data-too-large]');
    if (oversized) {
        event.preventDefault();
        oversized.reportValidity();
        return;
    }
    if (form.dataset.confirm && !window.confirm(form.dataset.confirm)) {
        event.preventDefault();
    }
});

// Prevent double submission of forms: disable the submit button once a
// form is submitted.
document.addEventListener("submit", (event) => {
    const form = event.target;
    if (!(form instanceof HTMLFormElement) || event.defaultPrevented) return;
    form.querySelectorAll('button[type="submit"]').forEach((btn) => {
        btn.disabled = true;
    });
});

// Warn about files over the upload limit as soon as they are chosen. The
// server enforces the limit regardless.
document.querySelectorAll('input[type="file"][data-max-bytes]').forEach((input) => {
    input.addEventListener("change", () => {
        const max = Number(input.dataset.maxBytes);
        const file = input.files && input.files[0];
        if (file && max > 0 && file.size > max) {
            input.dataset.tooLarge = "1";
            input.setCustomValidity(`This file is larger than the ${input.dataset.maxSize} upload limit.`);
            input.reportValidity();
        } else {
            delete input.dataset.tooLarge;
            input.setCustomValidity("");
        }
    });
});

// While a document is being processed, poll its status and reload the
// page when it changes. Polling stops after a while; reloading the page
// starts it again.
document.querySelectorAll("[data-status-url]").forEach((el) => {
    const url = el.dataset.statusUrl;
    const initial = el.dataset.status;
    // Which field of the status JSON to watch ("status" or "index_status").
    const field = el.dataset.statusField || "status";
    let remaining = 200; // about 10 minutes at 3 seconds
    const poll = async () => {
        if (remaining-- <= 0) return;
        try {
            const res = await fetch(url, {headers: {Accept: "application/json"}, credentials: "same-origin"});
            const type = res.headers.get("Content-Type") || "";
            if (!res.ok || !type.startsWith("application/json")) return;
            const body = await res.json();
            if (body[field] !== initial) {
                window.location.reload();
                return;
            }
        } catch (e) {
            // Network hiccup: try again on the next tick.
        }
        window.setTimeout(poll, 3000);
    };
    window.setTimeout(poll, 2000);
});
