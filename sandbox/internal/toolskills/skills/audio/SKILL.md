---
name: audio
description: Make spoken voice lines, sound effects and instrumental background music (MP3) with the shell command audio-mcp. Use it when a task needs voice audio, sound effects or music tracks.
---

# Make audio (`audio-mcp`)

`audio-mcp` makes MP3 files with ElevenLabs. The broker (the service that started your sandbox) sends the request and keeps the key; you do not need a key.

Run `audio-mcp help` to see the exact schemas, or call a tool directly:

- **Voice line** (the voice of this installation, you cannot change it; at most 1,000 characters for each call; limit 10,000 characters for each task; `language`: `"en"` (default), `"zh"` or `"es"`):
  ```sh
  audio-mcp make_voice '{"text":"Jump!","language":"en","output_path":"jump.mp3"}'
  ```
- **Sound effect** (`seconds`: `0.5` to `30`; description at most 1,000 characters; limit 20 sounds for each task):
  ```sh
  audio-mcp make_sound '{"description":"short paper pop, no voice, no music, no reverb tail","seconds":0.8,"output_path":"pop.mp3"}'
  ```
- **Instrumental music** (`seconds`: `3` to `120`, for a game the length of the round plus 2; description at most 2,000 characters; limit 3 tracks for each task; it can take a minute or more):
  ```sh
  audio-mcp make_music '{"description":"upbeat playful marimba loop, clean ending","seconds":20,"output_path":"bgm.mp3"}'
  ```

Rules:
- `output_path` must end in `.mp3`. An existing file is replaced.
- An apostrophe in the text ends the shell quotes. Write it as `\u0027` in the JSON: `{"text":"Don\u0027t stop!", ...}`.
- All agents on the task share the limits. The output shows what is left ("issue" in it is your task). Each call costs money: make each file one time, and make it again only when it is wrong.
- The broker runs at most 4 audio calls at the same time (2 for music). More calls wait.
- Exit codes: `0` OK; `1` the call failed (the reason is on stderr); `2` wrong arguments. If the limit is reached or the broker refuses, write it in your report; do not try again and again.
