import { createContext, useContext, useEffect, useState, type ReactNode } from "react";
import type { Actor, ApiClient } from "./api";

type Language = "zh-CN" | "en";
type Theme = "light" | "dark" | "system";
type Preferences = {
  language: Language;
  theme: Theme;
  setLanguage: (language: Language) => void;
  setTheme: (theme: Theme) => void;
  t: (zh: string, en: string) => string;
  date: (value: string | number) => string;
};

const PreferencesContext = createContext<Preferences | null>(null);
export const ApiContext = createContext<{ api: ApiClient; actor: Actor } | null>(null);

export function PreferencesProvider({ children }: { children: ReactNode }) {
  const [language, setLanguage] = useState<Language>(() => localStorage.getItem("runisle.language") === "en" ? "en" : "zh-CN");
  const [theme, setTheme] = useState<Theme>(() => {
    const saved = localStorage.getItem("runisle.theme");
    return saved === "dark" || saved === "system" ? saved : "light";
  });
  useEffect(() => {
    document.documentElement.lang = language;
    const system = window.matchMedia("(prefers-color-scheme: dark)");
    const apply = () => {
      const dark = theme === "dark" || (theme === "system" && system.matches);
      document.documentElement.classList.toggle("dark", dark);
      document.querySelector('meta[name="theme-color"]')?.setAttribute("content", dark ? "#020817" : "#fff");
    };
    apply();
    system.addEventListener("change", apply);
    localStorage.setItem("runisle.language", language);
    localStorage.setItem("runisle.theme", theme);
    return () => system.removeEventListener("change", apply);
  }, [language, theme]);
  const dateFormat = new Intl.DateTimeFormat(language, { dateStyle: "medium", timeStyle: "short" });
  return (
    <PreferencesContext.Provider value={{
      language, theme, setLanguage, setTheme,
      t: (zh, en) => language === "en" ? en : zh,
      date: (value) => dateFormat.format(new Date(value)),
    }}>
      {children}
    </PreferencesContext.Provider>
  );
}

export function usePreferences() {
  const preferences = useContext(PreferencesContext);
  if (!preferences) throw new Error("Missing console preferences.");
  return preferences;
}

export function useApi() {
  const context = useContext(ApiContext);
  if (!context) throw new Error("Missing authenticated API session.");
  return context;
}
