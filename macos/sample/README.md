# Sample app for the check of a Mac

Groundcrew uses this app to check that a Mac can build an iOS app, run a UI
test and record a film. The app has one screen with one button and one text.
It has no signing, no network and no dependency.

| File | Content |
|---|---|
| `project.yml` | The project for `xcodegen` |
| `Sources/` | The app (SwiftUI, iOS 17 or later) |
| `UITests/` | One XCUITest: it taps the button and waits for the new text |
| `maestro/check.yaml` | The same check as a Maestro flow, with a film |
| `plan.yml` | The test plan |

Run the plan from the root of the repository:

```
macos-run test macos/sample/plan.yml
```
