import { useEffect, useState } from "react";

export type Theme = "light" | "dark";

const KEY = "clinical-calc-theme";

function stored(): Theme | null {
  try {
    const value = localStorage.getItem(KEY);
    return value === "light" || value === "dark" ? value : null;
  } catch {
    return null; // The browser blocks storage. The system theme applies.
  }
}

/** The theme on the page, and a function that changes to the other one. */
export function useTheme(): [Theme, () => void] {
  const [chosen, setChosen] = useState(stored);
  const [system, setSystem] = useState<Theme>(() =>
    window.matchMedia("(prefers-color-scheme: dark)").matches
      ? "dark"
      : "light",
  );
  useEffect(() => {
    const query = window.matchMedia("(prefers-color-scheme: dark)");
    const follow = () => setSystem(query.matches ? "dark" : "light");
    query.addEventListener("change", follow);
    return () => query.removeEventListener("change", follow);
  }, []);
  useEffect(() => {
    if (chosen) document.documentElement.dataset.theme = chosen;
  }, [chosen]);
  const theme = chosen ?? system;
  return [
    theme,
    () => {
      const next = theme === "dark" ? "light" : "dark";
      setChosen(next);
      try {
        localStorage.setItem(KEY, next);
      } catch {
        // The choice lasts until the page closes.
      }
    },
  ];
}
