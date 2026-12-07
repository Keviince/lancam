"use strict";

const invite = location.hash.slice(1);
const status = document.getElementById("setup-status");
if (/Android/i.test(navigator.userAgent)) {
  document.getElementById("apple-setup").open = false;
  document.getElementById("android-setup").open = true;
}
if (!/^[\w-]{32}$/.test(invite)) {
  status.textContent = "请从电脑控制台重新扫码，获取完整的邀请链接。";
} else {
  fetch("/api/setup").then(async (response) => {
    if (!response.ok) throw new Error((await response.text()).trim());
    const data = await response.json();
    document.getElementById("fingerprint").textContent = data.fingerprint.match(/../g).join(" ");
    const link = document.getElementById("continue");
    link.href = data.origin + "/#" + invite;
    link.hidden = false;
  }).catch((error) => { status.textContent = error.message; });
}
