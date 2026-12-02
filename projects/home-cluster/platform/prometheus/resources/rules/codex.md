# `codex` alerts

| Alert | Fires when |
| --- | --- |
| `FactoryCodexQuotaLow` | A Codex grant has used 90% or more of a quota window for 5 min |
| `FactoryCodexQuotaExhausted` | A Codex grant is out of quota for 5 min. Coder and review turns fail until a person resets the plan or changes the account. The message gives, for each window the grant has used up, its reset time or that it has none; when no window reads 100%, every window's reset. It and `FactoryCodexQuotaLow` repeat every 120 h, not every 12 h. It suppresses `FactoryCodexQuotaLow` for the same grant |
| `FactoryCodexGrantNotReady` | A Codex grant is in a state other than `ready` (`login_required`, `refresh_blocked`, `error` or `missing`) for 10 min, also across a move between those states. The message names the current state |
| `FactoryCodexQuotaReadingStale` | The broker's newest Codex quota reading is more than 2 h old, or there is no reading at all, for 15 min, so the quota alerts could not fire |
