---
name: mobbin
description: Search real app screens, user flows of more than one screen, and website sections on Mobbin with the shell command mobbin-mcp. Use it for UI and UX research of other products and for visual design references.
---

# Design research in Mobbin (`mobbin-mcp`)

`mobbin-mcp` searches real screens and flows of other products in Mobbin. The broker (the service that started your sandbox) has the login; you do not need one.

Run `mobbin-mcp help` to see all tools and schemas, or call a tool directly:

- **Search screens**:
  ```sh
  mobbin-mcp search_screens '{"query":"music practice streak"}'
  ```
- **Search flows of more than one screen**:
  ```sh
  mobbin-mcp search_flows '{"query":"onboarding"}'
  ```
- **Search website sections**:
  ```sh
  mobbin-mcp search_sections '{"query":"pricing table"}'
  ```
- **Save an image** from a search result:
  ```sh
  mobbin-mcp save_image '{"image_url":"<exact image_url from result>","output_path":"ref.webp"}'
  ```

Rules:
- The shell shows a picture of a result only as a line such as `[image image/webp]`. To look at it, save it and open the file.
- Pass `image_url` unchanged from a search result. If the broker says that the URL is not from a search result, search again and use the new `image_url`.
- Saved pictures are only for research notes and reports: never commit them or put them in a product.
- Exit codes: `0` OK; `1` the call failed (the reason is on stderr); `2` wrong arguments.
- If the answer is "Mobbin is not connected", continue without Mobbin and say so in your report. Only the owner of this installation can connect it.
