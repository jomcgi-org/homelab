import {
  createContext,
  useContext,
  useEffect,
  useState,
  type ReactNode,
} from "react";
import { Selector } from "@astryxdesign/core/Selector";
import { Theme } from "@astryxdesign/core/theme";
import { sheetTheme } from "../theme";

import {
  choices,
  readPreference,
  writePreference,
} from "../lib/appearancePreference";

const Appearance = createContext<{
  value: string;
  change: (value: string) => void;
} | null>(null);

export function AppearanceProvider({ children }: { children: ReactNode }) {
  const [value, setValue] = useState(readPreference);
  const [media] = useState(() =>
    window.matchMedia("(prefers-color-scheme: dark)"),
  );
  const [dark, setDark] = useState(media.matches);
  useEffect(() => {
    const sync = () => setDark(media.matches);
    media.addEventListener("change", sync);
    sync();
    return () => media.removeEventListener("change", sync);
  }, [media]);

  function change(next: string) {
    if (!choices.includes(next)) return;
    setValue(next);
    writePreference(next);
  }

  const useDark = value === "Dark" || (value === "System" && dark);
  return (
    <Appearance.Provider value={{ value, change }}>
      <Theme theme={sheetTheme} mode={useDark ? "dark" : "light"}>
        {children}
      </Theme>
    </Appearance.Provider>
  );
}

export function AppearanceControl() {
  const appearance = useContext(Appearance);
  if (!appearance)
    throw new Error("AppearanceControl requires AppearanceProvider");
  const { value, change } = appearance;
  return (
    <Selector
      label="Appearance"
      options={choices}
      value={value}
      onChange={change}
    />
  );
}
