export const choices = ["System", "Light", "Dark"];

export function readPreference() {
  try {
    const saved = window.localStorage.getItem("grimoire.appearance");
    if (saved && choices.includes(saved)) return saved;
  } catch {
    // Browsers can deny access to storage.
  }
  return "System";
}

export function writePreference(next: string) {
  try {
    window.localStorage.setItem("grimoire.appearance", next);
  } catch {
    // The in-memory preference still applies for this visit.
  }
}
