# Let an agent test an iPhone app on your own Mac

Your agent works in Linux. To check a tap in an iPhone Simulator, it needs
Xcode. Give it access to a Mac for the test while it edits code in its sandbox.

![The sample app shows Tapped 1 in an iPhone Simulator after the UI test and Maestro flow pass.](../images/iphone-test.png)

*Still from the [v0.3.1 demo](https://github.com/can-can/groundcrew/blob/1c99ebebb476a83488984afa3916ffd531dcb008/docs/media/02-readme-loop.gif).
A real Simulator recording and a shortened log of the sample app.*

## Steps

1. Prepare an Apple silicon Mac with macOS 13 or later and Tart. Plan for
   150 GB of free space. The first VM image can take an hour or more.
2. In the portal, select **Machines → Add a Mac**. Choose which agents
   can send jobs. Enter the address of the computer with Docker as the Mac
   sees it. Follow the [join instructions](../macos.md#add-a-mac) on the
   Mac. Keep the one-time code private.
3. Wait for the image, Xcode check and sample test on **Machines**.
   Check that the sample film shows the button changing the text.
4. For a repeatable first task, give the permitted agent read access to
   this repository. Select **New task**, enter `can-can/groundcrew` and
   tag `v0.3.1`. Ask “Send the test plan in `macos/sample/plan.yml` as a
   macOS job. Report both test results and show the picture after the tap.”
5. For your own app, adapt the [sample plan](../../macos/sample/plan.yml)
   to your bundle ID, build, device and tests. Push the plan and code to
   GitHub. Start a task with that repository and the path to your plan.

## Result

The broker queues the job. The build VM on your Mac builds the app and
runs the plan. The sample checks that a tap changes “Not tapped” to
“Tapped 1”. Ask the agent for the test report, logs and any pictures or
films from `artifacts/test/`.

## Limits

This checks a Simulator. Hardware behavior still needs a device. Jobs on
one Mac share a build VM and repository jobs can receive a GitHub token.
Give access only to agents and code you trust. The [Mac guide](../macos.md#what-is-verified)
lists the new join flow as unverified on a physical Mac.

[Back to Groundcrew](../../README.md)
