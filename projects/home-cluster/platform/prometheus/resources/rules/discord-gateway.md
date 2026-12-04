# Discord gateway alerts

| Alert | Fires when |
| --- | --- |
| `BosunDiscordGatewayDisconnected` | For five minutes, every bridge target is missing, fails to scrape, or reports a disconnected gateway. A successful scrape from an older bridge without the gauge clears the timer. |
| `BosunDiscordBridgeMissing` | No bridge target scrapes successfully for five minutes. |
