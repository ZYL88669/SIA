"use strict";
"require view";
"require rpc";

const webVersion = "@SIA_WEB_VERSION@";
let appLoad;

function assetURL(name) {
    return L.resource("sia/" + name) + "?v=" + webVersion;
}

const methods = {
    status: rpc.declare({ object: "sia", method: "status", reject: true }),
    change: rpc.declare({ object: "sia", method: "change", params: ["body"], reject: true }),
    delay: rpc.declare({ object: "sia", method: "delay", params: ["id"], reject: true }),
    telemetry: rpc.declare({ object: "sia", method: "telemetry", reject: true }),
    "core-updates": rpc.declare({ object: "sia", method: "core_updates", reject: true }),
    batch: rpc.declare({ object: "sia", method: "batch", params: ["id", "after"], reject: true })
};

return view.extend({
    load() {
        appLoad ??= new Promise((resolve, reject) => {
            const script = E("script", { src: assetURL("app.js") });
            script.onload = resolve;
            script.onerror = reject;
            document.head.append(script);
        });
        return appLoad;
    },

    render() {
        const mount = E("div", { class: "sia-root" }, E("p", { class: "sia-loading" }, "正在加载连接设置…"));
        const css = assetURL("app.css");
        if (!Array.from(document.querySelectorAll("link")).some(link => link.getAttribute("href") === css)) {
            document.head.append(E("link", { rel: "stylesheet", href: css }));
        }
        requestAnimationFrame(() => window.SIA.mount(mount, (method, payload) => {
            if (method === "status") return methods.status();
            if (method === "delay") return methods.delay(payload.id);
            if (method === "telemetry") return methods.telemetry();
            if (method === "core-updates") return methods["core-updates"]();
            if (method === "batch") return methods.batch(payload.id, String(payload.after));
            return methods.change(payload);
        }));
        return mount;
    },

    handleSave: null,
    handleSaveApply: null,
    handleReset: null
});
