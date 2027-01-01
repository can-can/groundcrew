---
name: macos-run
description: Run work that needs macOS (xcodebuild, xcrun, iOS Simulators, XCTest, Maestro) in a build VM on a Mac with the shell command macos-run. Use it to build an app for an Apple system or to run its tests. Send tests as a test plan (macos-run test), because the runner owns the Simulators. The skill also tells how you get the result of a job.
---

# macOS jobs (`macos-run`)

Your sandbox is Linux. `macos-run` sends work that needs macOS (`xcodebuild`, `xcrun`, iOS Simulators, Maestro, a macOS desktop app) as a job to a build VM on a Mac. The broker (the service that started your sandbox) keeps the queue. Run `macos-run help` for all options. When the output of the program says "issue", it means your task.

This installation has {{if eq .Macs 1}}one Mac{{else}}{{.Macs}} Macs{{end}}. At most {{if eq .Plans 1}}one test plan{{else}}{{.Plans}} test plans{{end}} can run at the same time{{if gt .Macs 1}} on all Macs together{{end}}. A build VM has about {{.MemoryGB}} GB of memory. All agents and projects share {{if eq .Macs 1}}it{{else}}the VMs{{end}}.

Use `macos-run` **only** for work that needs macOS. Do not use a macOS job to read web pages or to call web APIs, and do all other work in your sandbox.

**Lint Swift code in your sandbox first, not on a Mac.** If the repo has a `.swiftlint.yml`, run `swiftlint --strict` in the repo root before each `macos-run test` or `submit`. Correct the violations of your change first: many projects lint in the build, so one violation stops the whole job after the wait in the queue. The sandbox skips the rules that need SourceKit and names them (`Skipping enabled rule ...`); this is normal, the build on the Mac checks them. Do not send a job only to lint.

## After you send a job
{{if .Wakes}}
Send the job or the jobs that you need, then **end your turn** immediately. The broker wakes you when all macOS jobs of this task are done, and the wake-up text has the results. If a job fails while others still wait or run, the wake-up comes after about 2 minutes: the text then names the jobs that did not end. Cancel each one whose result has no use now (`macos-run cancel <job ID>`), for example because it tests a commit that you will change. For the others, a later wake-up comes. Do **not** call `macos-run wait`, do **not** `sleep`, and do **not** read `macos-run status` or `list` again and again: the broker refuses this while a job is active. If you cancel all jobs that did not end, no more wake-up comes for them.

One exception: if the `next:` line that `macos-run` prints says that this run gets no wake-up, do what that line says.
{{else}}
This run gets no wake-up. Wait for the result yourself, then read the results:

```sh
macos-run wait <job ID>
```

- `macos-run test` and `macos-run submit` print the job ID on stdout. If you sent more than one job, wait for each one.
- `wait` stays until the job is done, then it prints the state, the results folder and the last log lines. Exit codes: `0` the job passed; `1` it failed or was cancelled; `3` an error of `macos-run`.
- The queue and the job can take a long time. Give your shell tool a long time limit. If the shell tool stops the command, run the same `wait` again: the job continues.
- Do not finish your work before you have the result: no other run reads it for you.
{{end}}
## Tests: send a test plan, do not touch a Simulator

For XCTest, XCUITest and Maestro, **always use `macos-run test`**. The runner in the VM makes, starts, films and stops the Simulators.

```sh
macos-run plan-help                                  # the plan format, with an example
macos-run test -C <repo> <plan.yml>                  # all tests of the plan
macos-run test -C <repo> <plan.yml> --only <test>    # one test: its name in the plan, or Target/Class/method
macos-run test -C <repo> <plan.yml> --failed-of <job ID>   # only what failed or did not run in that job
macos-run test -C <repo> <plan.yml> --build-only     # only prepare, checks and build: no Simulator, no test
```

A test with no `name` in the plan has its XCTest ID or its flow path as its name.

**The order of the runs of a task.** A full run costs the most Mac time. Do not send the full plan after each fix:
1. While you write code and you only want to know if it compiles: `--build-only`. Do not send it before a test run: each test run builds too.
2. First test of the finished change: commit it, then the full plan.
3. A test failed: find the cause, fix it, commit, then `--failed-of <ID of the last job with failures>`. Repeat this step until these tests pass. If a `--failed-of` run has failures again, use the ID of that run next.
4. When they pass: the full plan **one time**, on the final commit. Only a full run with no changes outside a commit is evidence for the owner. If step 2 passed on the final commit, it is the evidence, and you do not run the plan again.

**The broker enforces this order.** It counts the failures of each test for each task:
- A test failed: the broker refuses the full plan until that test passes in a run with `--failed-of` or `--only`. If the test is not in the plan now, or if you must have the results of all tests, add `--full-because "<reason>"`. The reason is in the title of the job.
- A test failed 3 times in a row (each device counts on its own): {{if .Wakes}}the broker takes no more runs of it until a person answers on the issue. Do not try again, do not rename the test and do not remove it from the plan. Write a comment for the owner: what the test shows (with the picture from `failures/`), what you tried, and what you think the cause is (the app, the test or a slow Mac). Then end your turn. After the answer you have 3 new tries.{{else}}stop. Tell the person what the test shows, what you tried, and what you think the cause is, before you try again.{{end}}

- The plan is a YAML file in the repo that git does not ignore. It has `prepare` (optional, for example clone sibling repos at fixed commits, or `xcodegen generate`), one `build` that uses `$GC_XCODEBUILD_ARGS`, the devices (at most one iPad and one iPhone), and the tests with their scenario names.
- If the repo has a plan already, add your tests to it. If not, write one from `plan-help` and the build steps of the repo (for example in `.github/workflows`).
- **One task = one plan** with all its tests. Two plans of one task for the same repo cannot run together in one VM.
- For each scenario that the owner must see, use a Maestro flow with `film: true`. An optional `setup` flow runs before the filmed part.
- Never put `simctl` or `-destination` in a plan; name the devices only in `devices`. Do not write scripts that boot, erase or shut down a Simulator.
- The Simulators run without the background services that most apps do not need. iCloud, StoreKit, photos, Live Activities and speech are on; real push does not work in the VM. If your test needs a different group (for example widgets, universal links, Health, Spotlight), add it to the plan, for example `services: [widgets]`; `plan-help` has the list. If a test fails and you think that a missing service is the cause, run it one time with `services: [all]`, and write in your report what you found.
- A failed test does not run again by itself. Find the cause first; then use `--failed-of`.

## Other macOS work: `submit`

Use `macos-run submit` only for macOS work that is not a Simulator test (for example an archive, or a macOS desktop app). If a plan cannot express a test, use `submit`, and write in your report what the plan could not do.

```sh
macos-run submit -C <repo> [--artifact <path>] -- <command>
macos-run submit -C <repo> -- 'cd App && xcodebuild -version'   # with && or a pipe: one text in quotes
```

The command runs with `bash` in the repo root. No test plan runs in the VM during a `submit` job, so a `submit` job can hold up the tests of all other tasks.

## What goes to the Mac
- The repo must have its `origin` on GitHub, and the commit on which your work starts must be on GitHub. `macos-run` sends your local commits, changes and new files as a patch (at most 64 MiB), so you do not need to push first.
- Files that git ignores do not go. Make them in the job: in `prepare` of the plan or in the command (for example copy `Local.xcconfig.example` to `Local.xcconfig`).
- Time limit: `--timeout`, default 2 hours for `test` and 60 minutes for `submit`, at most 4 hours. A task can have at most 6 jobs that wait or run.

## Results

The results are in `.macos-jobs/<job ID>/` in the work folder of your run; `macos-run` prints the path in the `log:` line.
- `log.txt` and `result.json` (state, exit code, error).
- `artifacts/test/`: the results of a test plan. Read `results.json` and `failures/` first, then look at the pictures in `shots/` and the videos in `videos/`. Give `report.html` and the videos to the owner with your report.
- `artifacts/files/<path>`: the paths of `--artifact`. `artifacts/extra/`: the files that the job wrote to `$GC_ARTIFACTS`. All artifacts of a job together have at most 512 MiB.

Read the log and the artifacts before you report. If `git status` in the repo shows `.macos-jobs/`, add the line `.macos-jobs/` to `.git/info/exclude` before the next job. If not, the old results go to the Mac with your patch, and the run does not count as evidence. Never commit this folder.

The exit code of a test plan job (`exit_code` in `result.json`): 0 all passed; 1 a test or a check failed; 2 the plan is not correct; 3 `prepare` or the build failed; 4 some tests did not run; 75 no Simulator started (a fault of the Mac, not of your code). For each job: 90 the VM could not get the repo or the base commit from GitHub; 91 the patch does not apply. A `submit` job has the exit code of your command.

If the error says "fault of the Mac", the broker tried the job two times. Send it again later, or write it in your report. If it says "this job filled the disk" or "this job used all processes", the broker measured that and did not try again: make the job smaller, then send it again. In each case, read the log too: it can show a failure of your code.

## Rules
1. **Do not use `macos-run` from a subagent.** {{if .Wakes}}The wake-up comes to you, not to the subagent.{{else}}Send the jobs yourself and wait for them yourself.{{end}}
2. **Self-contained jobs**: {{if gt .Macs 1}}a job can run on each of the {{.Macs}} Macs, and they share no files. {{end}}Do not rely on files that an earlier job left. Clone sibling repositories in the job at fixed commits.
3. **Work only in your job folder.** Each Mac has one VM for all agents and projects: do not read, change or delete the folders of other jobs, and do not install or change tools, settings or accounts of the VM.
4. **Do not waste the queue.** Put the steps of one check in one job (build once, then test). The tasks get a Mac in turn, so more jobs do not give you more Mac time.
5. **A newer job replaces the same job that waits.** If you send the same command or the same plan again while the earlier job still waits, the new job takes its place, and the earlier one ends as `cancelled` ("replaced by job <ID>"). This is normal; use the result of the new job.
6. **Do not hide a failure.** A job must fail when a step fails: do not mask an exit code, and use `set -o pipefail` with a pipe. Undo each change that a job makes outside its folder.

## Simulators and build data in a `submit` job

A test plan needs none of this.
- There is no screen (`open -a Simulator` does not help). Boot a Simulator with `xcrun simctl` and use its UDID.
- Do not make a Simulator RAM disk (`hdiutil ... ram://`), also if the CI recipe of the repo does it: the VM has about {{.MemoryGB}} GB of memory, and a RAM disk takes it from the build and the Simulators.
- Use at most 2 Simulators in a job. The job log shows `== macos job: N of M processes in use` at the start. A booted Simulator uses about 250 processes, and `posix_spawn failed: Resource temporarily unavailable` means that the limit M was reached.
- Use the same Simulators again and do not make new ones for each job: each device keeps 2 to 7 GB on the disk. Give them a name with `$GC_JOB_SLOT` and no task or job number, for example `job-ipad-$GC_JOB_SLOT`: a different `submit` job can run in the same VM with another slot.
- Shut down the Simulators that you started at the end of the job, by UDID. Do not use `shutdown all` or `erase all`. Before a job starts, the broker shuts down all Simulators if no other job runs in the VM, so boot what you need in each job.
- Your job folder stays between the jobs of the task on the same Mac, but each job resets it to your code and deletes the untracked files that git does not ignore. So put `-derivedDataPath` in a folder that git ignores (for example `.build/DerivedData`): then the next build is fast. Delete an old `.xcresult` bundle before you use its `-resultBundlePath` again.
- When the VM has less than 15 GB of free disk, the broker can erase the content of all Simulators and delete the oldest job folders of other tasks. Never rely on app data or a sign-in that an earlier job left in a Simulator.
