import { useSyncExternalStore } from "react";

export type Theme = "light" | "dark";
const KEY = "shiplet-theme";
const listeners = new Set<() => void>();

/** Light unless the user chose dark. Any other stored value (such as the old "system") means light. */
export function getTheme(): Theme {
  try {
    return localStorage.getItem(KEY) === "dark" ? "dark" : "light";
  } catch {
    return "light";
  }
}

export function applyTheme(t: Theme = getTheme()) {
  document.documentElement.classList.toggle("dark", t === "dark");
}

export function setTheme(t: Theme) {
  try {
    localStorage.setItem(KEY, t);
  } catch {
    // storage blocked: the choice lasts until reload
  }
  applyTheme(t);
  listeners.forEach((fn) => fn());
}

export function toggleTheme() {
  setTheme(getTheme() === "dark" ? "light" : "dark");
}

export function useTheme(): Theme {
  return useSyncExternalStore(
    (fn) => {
      listeners.add(fn);
      return () => void listeners.delete(fn);
    },
    getTheme,
    () => "light" as Theme,
  );
}
