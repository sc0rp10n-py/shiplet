/* global localStorage, document */
// Runs from <head> before the first paint, so dark mode never flashes.
// It is a separate file because the CSP allows scripts from 'self' only.
try {
  if (localStorage.getItem("shiplet-theme") === "dark") document.documentElement.classList.add("dark");
} catch {
  // storage blocked: stay light
}
