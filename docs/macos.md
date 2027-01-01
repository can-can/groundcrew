# The macOS module

The macOS module is optional. Groundcrew works with no Mac. To add a Mac, use
the page Setup or the page Machines of the portal: it gives you one command for the
Mac (see [Add a Mac](#add-a-mac)). The scripts are for a computer that cannot
open the portal, and for the [old way](#the-old-way-scriptsadd-macsh).

> **Verified on one Mac** (19 December 2026; Tart 2.40.1, the Docker engine
> on the same Mac): the install as a service of the user, the VM image, jobs,
> the queue, a cancel, a broker stop, a wrong token and a wrong certificate.
> **Not verified:** the join command, the check of a new Mac and the system
> service on a real Mac (only on a virtual one), a Mac on a different computer than the Docker host, and
> the mesh option. See
> [What is verified](#what-is-verified).

Does a job need Docker, and not macOS? Then add a Linux machine: `docs/linux.md`.

## What it does

An agent works in its Linux sandbox. A sandbox cannot run Xcode. With this
module, the agent sends the macOS steps (a build, tests, a Simulator) as a
**macOS job** with the program `macos-run`, which is in the sandbox image.
The broker puts the job in a queue and runs it in a **build VM**: a macOS VM
that [Tart](https://tart.run) runs on one of your Macs. The log and the
artifacts of the job come back to the work folder of the agent.

```
 sandbox (Linux)            Docker host                      Mac with Tart
 +-------------+  job API  +----------+   TLS, port 8093   +----------------+
 | agent       | --------> |  broker  | <----------------- | host agent     |
 | macos-run   |           |          |   (the Mac         | gc-host      |
 +-------------+           +----------+    connects out)   |   tart exec    |
                                                           |  +----------+  |
                                                           |  | build VM |  |
                                                           |  +----------+  |
                                                           +----------------+
```

The parts:

| Part | Where | What |
|---|---|---|
| Host agent `gc-host` | On each Mac, as a launchd service | Connects out to the broker. Does what the broker asks: list, create, start, stop and delete build VMs, and run a command in a build VM (`tart exec`). |
| Listener for the Macs | In the broker, port 8093 (TLS 1.3) | Accepts the host agents. The broker opens it while there is a Mac that joined, a Mac of `.env`, or an open join code. |
| VM image | In Tart on each Mac | The image with Xcode and the tools. Each build VM is a clone of it. The host agent builds it when the broker asks, or you build it with `macos/vm-image/build-image.sh`. |
| Build VM | In Tart on a Mac, name `gc-<16 hex characters>` | One on each Mac. The jobs of all agents and workspaces use it. It stays between jobs, so the next build is fast. |

A job does this in the build VM: it gets the repository from GitHub at the
base commit, applies the changes of the agent as a patch, runs the command,
and sends back the log and the artifact files. The branches `origin/*` are those
of GitHub at the start of the job. If their update fails but the base commit is
there, the job runs, and its log has a warning.

### The queue

A Mac is a small resource, so the queue does these things to use it well:

- **A newer job replaces the same job that waits.** When an agent sends a
  job again for the same issue, with the same repository, command, test
  account and artifacts, and the older job still waits, the newer job takes
  the place of the older one in the queue. The older job ends as
  `cancelled`, with the text "replaced by job <ID>". A job that runs is not
  replaced. A job with a different command is a different job, and it
  waits in the queue as usual.
- **The issues get a Mac in turn.** When jobs of more than one issue wait,
  the next job is from the issue whose last job started the longest time
  ago. An issue with many jobs cannot keep the other issues out. The jobs
  of one issue keep their order.
- **A job starts with no Simulators of earlier jobs.** A build VM stays
  between jobs, and a Simulator that an earlier job did not shut down keeps
  its processes (about 250 for each Simulator; macOS permits about 1333
  processes for the user in a VM with 8 GB). Before a job runs, and when no
  other job runs in the VM, the job script shuts down all Simulators. The
  job log shows this, and the number of processes in use:

  ```
  == macos job: stopped 2 Simulator(s) of earlier jobs
  == macos job: 173 of 1333 processes in use
  ```
- **A job keeps the disk of the build VM usable.** The data of the
  Simulators is the biggest part of that disk (2 to 7 GB for each device
  that jobs used). When the free space is below 15 GiB, and no other job
  runs in the VM, the job script erases the content of all Simulators (the
  devices and their names stay). If that is not sufficient, it deletes the
  work folders of other issues, the oldest first. The broker does the same
  erase before it sends the patch, when less than 2 GiB are free. So a job
  must not need the content that an earlier job left in a Simulator.

### Test plans: the runner owns the Simulators

`macos-run submit -- COMMAND` runs a command of the agent, and that command
manages its Simulators. For tests there is a better way: the agent sends a
**test plan**, and does not touch a Simulator.

```sh
macos-run plan-help                      # the format, with an example
macos-run test tests/plan.yml            # send all tests of the plan
macos-run test tests/plan.yml --only maestro/open.yaml
macos-run test tests/plan.yml --failed-of <job ID>
macos-run test tests/plan.yml --build-only
```

After a fix, `--failed-of` runs only the tests that failed or did not run in
the earlier job. When they pass, one full run gives the evidence.

The broker counts the failures of each test, on each device, for each issue and
agent. Two rules save the time of the Macs:

- **The failed tests first.** After a failure, the broker refuses the full plan
  (`409`) until the failed tests pass in a run with `--failed-of` or `--only`.
  The agent can add `--full-because "REASON"`, for example when the test is not
  in the plan now. The title of the job shows the reason.
- **Three failures in a row stop a test.** The broker then takes no run with this
  test, also not with a reason. It tells the agent to write on the issue what it
  found. When a person (not an agent) writes a comment on the issue after the
  last failure, the test has three new tries. This rule needs an issue of
  Multica; the other rule is for all runs.

A pass starts the count again. A test that did not run, a build that failed and
a fault of the Mac do not count. The counts stay after a start of the broker.

`--build-only` does the prepare commands, the checks and the build, and
starts no Simulator. It uses the same folder and destinations as a full run,
so the next run of the issue on this Mac builds only what changed. It takes
the place of one plan in the VM.

A test plan is a YAML file in the repository. It names the prepare commands,
the build, the XCTest entries, the Maestro flows, and the device of each
test (`ipad`, `iphone`). `macos-run` reads the plan before it sends it, so a
flow that does not exist gives an error in the sandbox and uses no Mac.

In the build VM, the broker starts the runner `gc-test` (it is in the broker
image, and the broker copies it to the VM). The runner:

1. makes the Simulators of this plan, starts them, and waits until they are
   ready. Their names are `gc-ipad-N` and `gc-iphone-N`; N is the place of
   the plan in the VM. A plan touches only the Simulators with its number.
   The first start of a Simulator takes some minutes, because iOS prepares
   its data: the runner waits until the Simulator is calm. The runner turns
   off the background services of iOS that most apps do not need (see
   below), so a Simulator is small and starts faster. The Simulators
   stay for the next plan, and later starts take seconds;
2. does the prepare commands and the build one time;
3. runs the tests of each device one after the other, films the flows that
   have `film: true`, and keeps pictures and logs;
4. turns its Simulators off, also after an error or a cancel.

A test that fails does not run again: a second run can hide a real fault. The
runner repairs only faults of the tool (for example a Simulator that does not
start, or Xcode that did not start the app in its time limit), and then it
runs only the test that had the fault again. The report shows this.

The results are in `artifacts/test/` of the job: `report.html` (open it to
see all tests, videos and pictures), `results.json`, `videos/`, `shots/`,
`failures/` and `logs/`. The text that wakes the agent has the summary. The
exit code tells what occurred:

| Exit code | Meaning |
|---|---|
| 0 | All tests passed (with `--build-only`: the checks and the build passed) |
| 1 | One or more tests or checks failed |
| 2 | The plan is not correct |
| 3 | A prepare command or the build failed |
| 4 | Some tests did not run (cancelled, or the time limit) |
| 75 | No Simulator started. This is a fault of the Mac; the broker runs the job one more time |

#### Small Simulators

A Simulator as Apple makes it starts about 250 processes, and after each start
they use the CPUs of the VM for minutes. The runner uses the library
[simslim](https://github.com/MobAI-App/simslim) (MIT license, a fixed version
in `sandbox/go.mod`) to turn off services such as Siri, widgets, Health and
Maps. In one measurement an iPad Simulator went from 242 to 95 processes, and
from 2.4 to 0.8 GB of memory.

- iCloud, StoreKit, photos, Live Activities and speech are always on.
- The push service is off. In a build VM it gets no connection to Apple, and
  it tries again without a pause: it and the log service used more than one
  CPU. `services: [store]` turns it on.
- A plan names each other group that it needs: `services: [widgets, web]`. The
  list of the groups is in `macos-run plan-help`.
- `services: [all]` gives a Simulator as Apple makes it. Use it to find out if a
  missing service is the cause of a failure.
- The report shows the number of services that are off. When an iOS ignores the
  setting, the tests run on a Simulator with all services, and the report has a
  note.

#### More than one test plan at the same time

Two settings. On the page Machines of the portal, select "Change" at the Mac. For a
Mac of `.env`, you can also write them in `.env`:

- "Test plans at the same time", `GC_MACOS_HOST_PLANS=studio=2`: 2 test plans at
  the same time in the build VM of the Mac `studio` (the default is 1, the limit
  is 4).
- "Devices for each test plan", `GC_MACOS_TEST_LANES=studio=2`: the iPad tests and
  the iPhone tests of one plan run at the same time (the default is 1: first one
  device, then the other).

So a VM has at most plans x lanes Simulators that run a test. The rules:

- A plan goes first into a build VM that has a free place, and then to a Mac
  that is free. (A command of `macos-run submit` takes a free Mac
  first.)
- Plans of all agents and workspaces share the VM, but two plans of the same
  issue do not run together. Put all tests of an issue in one plan.
- A plan and a job of `macos-run submit` never share a VM, because the
  command of a `submit` job can stop all Simulators.
- A job that waits for a free Mac holds one Mac: the one with the fewest empty
  places. Plans behind a waiting command do not go there, and they fill the
  other Macs. With one Mac, they wait. The command also takes a different Mac
  when that one is free first.
- Each plan has its own clone, build folder, Simulators, Maestro home and
  Maestro port. The plans of a VM prepare their clones one after the other.
- Before a plan starts its Simulators, it waits until there is room for them:
  the processes in use and 160 for each Simulator (320 with `services: [all]`)
  must stay below 80 % of the limit of the VM. It waits for 30 minutes at most.

### A job does not depend on a connection

A job runs in the build VM apart from the command that started it. Its
folder `~/gc-jobs/run/<ID>` in the VM has the job script, the output, the
process ID and, at the end, the exit code. The broker follows the job: a
second command sends the new bytes of the output. So these events do not
stop a job:

- **The connection to the Mac breaks.** The job continues. The broker
  connects again each 5 seconds, for 10 minutes at most, and reads the
  output from the byte where it stopped. The job log gets one line:

  ```
  == macos job: the connection to the Mac broke (...); the job continues in the VM and the broker connects again
  ```
- **The broker stops and starts again** (an update, for example). The
  broker keeps the queue, the jobs that run, their patches and the
  wake-ups that are not sent in `--jobs-state-dir` (default
  `/work/home/.jobs`, on the volume of the key homes). After the start, the
  queue is there again, each job that ran is followed again, and each agent
  gets its wake-up. The time limit of a job counts from its first start.
  The files have no token: the broker reads the GitHub token and the test
  token again after the start. A token of the sandbox API is good for one
  run, as before.
- **The host agent of the Mac starts again.** This is the same as a
  connection that breaks.

When the build VM itself stops during a job, the job is lost. The broker sees
this at its next try and runs the job one more time.

The first broker start with this version is different: a job that the older
broker started is not apart from its connection, so it ends when that
broker stops. Do that update when no macOS job runs.

A broker stop still ends the runs of the agents in the sandboxes (the
program of a run talks to the broker all the time). An agent that waits for
a macOS job has no run, so it loses nothing.

A job that is cancelled, or that is at its time limit, is stopped in the
VM. A job that no broker follows (after a loss of the saved state, for
example) is stopped and removed when the next job starts alone in that VM.

### When the agent wakes up

- **All jobs of the task ended.** The agent wakes up one time, with all results.
- **A job failed, and other jobs of the task wait or run.** The broker waits 2 minutes:
  the jobs of one change often fail together, and then one wake-up has all of them. After
  that, the agent wakes up with the results that are there. The text names the jobs that
  did not end and the command to cancel each one (`macos-run cancel ID`,
  `linux-run cancel ID`). The broker cancels none of them: the agent decides.
- **The jobs that the agent did not cancel** give a later wake-up, with only their
  results. Each result comes one time. A cancelled job gives no wake-up.
- Between two wake-ups before the end of all jobs there are 10 minutes or more, so jobs
  that fail one after the other do not start the agent each time. The end of the last
  job does not wait for this.

A start of the broker does not change these times. Code: `wakeIfDone` and
`wakeFailed` in `jobs.go`.

### The results do not stay on the Mac

A job writes its results to `~/gc-jobs/out/<ID>` in the VM. When the job ends, also
after a failure, a cancel or its time limit, the broker copies them to the work folder
of the agent. Only when the VM said that the copy is complete, the broker deletes them in the VM,
and then the folder `~/gc-jobs/run/<ID>`.

- **The connection breaks during the copy.** The results stay in the VM. The broker
  copies them again from the start, each 5 seconds, for 10 minutes at most. After that,
  the job has the fault `mac-no-answer`, and its second run on this Mac only copies them.
- **The broker stops during the copy.** The next broker copies them again.
- **The broker cannot use them** (they are bigger than 512 MiB, or a file cannot be
  read). The job ends, its log or its result tells the cause, and the next job on this
  Mac deletes them.

Each job first deletes the old results in the VM: those of a job that does not run and
has no folder `~/gc-jobs/run/<ID>` any more. So the results that older versions of
Groundcrew left go away with the first job after the update.

### A fault of the Mac is not a result of the job

The broker knows these faults of a Mac:

| Fault | How the broker sees it |
|---|---|
| `mac-no-answer` | The Mac or the build VM did not answer before the job started, or the connection did not come back in 10 minutes |
| `vm-stopped` | The job script does not run and gave no exit code (the VM stopped during the job) |
| `disk-full` | The job failed, the disk was full during the job, and the job did not fill it itself (see below) |
| `process-limit` | The job failed, its log says that no process could start ("fork" or "posix_spawn", "Resource temporarily unavailable"), the script of the job saw the same, and the job did not use all the processes itself |

A job that fails with one of these faults goes back to the front of the
queue and **runs a second time**. The agent gets no wake-up for the first
run. The log of the first run stays as `log-run1.txt` in the results
folder, and `result.json` has `"attempt": 2` and the name of the fault.
After `mac-no-answer` and `vm-stopped`, the Mac gets no new job for 2
minutes, so the second run goes to a different Mac if one is free. If the
second run fails with a fault of the Mac also, the job fails with the text
"fault of the Mac: ...". For `disk-full` and `process-limit`, the text has the
numbers and says that the log can also show failures of the code: the broker knows
that the computer was full, not that the code is good.

**How the broker knows that the disk was full.** Words in the log are no proof: a test
can print them. The script of the job reads the free space one time each second,
from the start to the end of the command. On a Linux machine it also reads the disk
of Docker, if that is a different one. The numbers go to the broker apart from the log.

| What the script measured | Result |
|---|---|
| The lowest free space was more than 2 GiB | The disk was not full. The failure is the result of the job |
| 256 MiB to 2 GiB | The disk was full only if the log says so too ("no space left on device", in upper or lower case) |
| Less than 256 MiB | The disk was full |

**Who filled it.** A second run helps only if it was not the job:

| Case | Result |
|---|---|
| The command started with less than 15 GiB of free space | A fault of the computer: second run |
| Other programs took space, and the disk was not full without them | A fault of the computer: second run |
| The job itself took the space | No second run. The agent gets the free space at the start and at the lowest, and makes the job smaller |
| The script could not find out who took it, or a different job ran at the same time and gave its space back | A fault of the computer: second run |

The space of a job is: the files that it wrote in the home folder and in the folders
for temporary files, what it added to Docker, and the space that came back before
its end. For processes the rule is the same: a job that started with less than half
of the limit, with no other job, and came to the limit, used them itself.

Known limits: a disk that has space but no more file entries (inodes) is not
"full" here. A test plan gets this check only when its build failed.

The portal shows, for each Mac, what the last job read in the build VM (the
free disk space and the number of processes) and the last fault.

Files of the module:

| File | Where you run it |
|---|---|
| `compose.macos.yml` | Docker host: the compose file for Macs with their settings in `.env` (the old way) |
| `scripts/add-mac.sh` | Docker host, in a container: adds or removes a Mac at the broker |
| `macos/install-host-agent.sh` | On the Mac: installs, shows or removes the host agent |
| `macos/build-host-agent.sh` | In a Go container: builds `gc-host` |
| `macos/vm-image/build-image.sh` | On the Mac: builds the VM image by hand |
| `sandbox/internal/hostlink/vmimage/` | The scripts and settings of the VM image. They are a part of the program `gc-host` |

## Security model

**What runs on the Mac.** One program, `gc-host`, as your user (not as
root). It listens on no port. It needs no SSH: Remote Login can be off. It
runs only the `tart` program, with a fixed set of commands, and the scripts
that build the VM image. These scripts are inside `gc-host`. A VM name must
have the form `gc-<16 hex characters>`, so the broker cannot stop or delete
your other VMs. Text from the broker never goes to a shell on the Mac: a
command of a job is one argument for `bash` **in the VM**.

**What the broker can do to the Mac.** It can make, start, stop and delete
build VMs, and run commands in them. So a person who controls the broker
controls the build VMs, and uses the CPU, memory and disk of the Mac.

The broker can also ask for the state of the VM image and for the build of
the image. The build uses only the scripts inside the host agent and the
settings on the Mac. The broker sends only the name of the request: no
script, no version and no other value. The host agent starts no build when a
build runs or when the image is there. So the broker cannot run a command of
its choice on the Mac itself.

**How the two sides know each other.**
- The Mac knows the broker by its certificate. The host agent has the SHA-256
  fingerprint of the certificate in its configuration and refuses each other
  certificate. No certificate authority is involved.
- The join command has the SHA-256 of the public key of the broker (the pin).
  `curl` checks the pin for each file that the Mac gets, from the first request
  on. The option `-k` stops only the check of the name and of the authority. So
  the Mac runs nothing from a different server.
- The broker knows the Mac by a token. Each Mac has its own token of 32
  random bytes. The broker makes it when the Mac joins, or
  `scripts/add-mac.sh` makes it when you run it.
- A Mac gets its token with a **join code**. The code is good one time, for 30
  minutes, and each Mac has only one open code. After 10 bad codes in 10
  minutes, all open codes end; then make a new one. The log has only the first
  bad code of each 10 minutes. The code is in the join command only. The broker
  keeps its SHA-256 in memory, and no log has it. A restart of the broker ends the
  open codes.

**Where the tokens are.**

| Place | What |
|---|---|
| Volume `groundcrew-key-homes`, `.settings/macs.json` | The Macs of the portal, each with the SHA-256 of its token. |
| The secret store of the broker, name `machines-cert` | The certificate that the broker made for the listener, and its private key. The broker makes them one time, and only when `secrets/` has no certificate. An installation from before the secret store has them in the volume `groundcrew-login-store` (`hosts/hosts_cert.pem`, `hosts/hosts_key.pem`): the broker takes them into the store at its first start, so no Mac joins again. |
| Docker host, `secrets/hosts_tokens` | For Macs of `scripts/add-mac.sh`. One line for each Mac: the name and the SHA-256 of its token. The broker does not have the tokens. |
| Docker host, `secrets/hosts_cert.pem`, `secrets/hosts_key.pem` | The certificate of `scripts/add-mac.sh` and its private key. When they are there, the broker uses them and not its own. |
| Your copy of the join block of `scripts/add-mac.sh` | Name, broker address, certificate fingerprint and the token. It is only for the install. Delete it after the install; then a new install needs `--new-token`. |
| Mac, the keychain, item `dev.groundcrew.host-token` | The token. For a service of the user it is in the login keychain. For a system service, which starts before you sign in, it is in the system keychain. |
| Mac, `~/.config/gc-host/token` | Only on a Mac that joined with an older version: the token, mode 600. The page Machines says it. A new join command moves the token to the keychain and deletes the file. |

**What the keychain protects.** The token is not in a file that a copy of the disk or a
backup shows. The host agent reads it with `/usr/bin/security`, a program of macOS, because our
program has no certificate of Apple. So each program that runs as you can ask for the
token too, while the keychain is open. When the login keychain is locked, the host agent waits
and shows no question. After a restart of the Mac, it connects when you sign in; with a
system service it connects before that.

No script has a secret in it. Only `scripts/add-mac.sh` prints a token: the join block, one
time. `secrets/` is not in git.

**What a build VM can reach.** Tart gives a VM its default network (NAT
through the Mac). So a build VM can reach the internet, **and also the
network of the Mac** (other computers on your LAN, and services of the Mac
itself). This module does not change that; see [Known limits](#known-limits).
A build VM cannot read the files of the Mac: no folder of the Mac is shared
with it.

**What a job has in the VM.** The code of the repository, the patch of the
agent, and a GitHub token of that agent for the time of the job (in the
environment of the job, as `GH_TOKEN`; the job gets the repository with it). With a
GitHub App, this token is only for the repository of the job and ends after one hour.
A job does not get the model token of the agent, and the VM image has no key
and no token. The agent decides the command of the job, so think of the
build VM as a place where code that you did not read can run. Do not put
signing keys or other secrets in the VM image.

**All jobs share the VM.** The jobs of all agents and workspaces run in the
same build VM as the same macOS user, and the VM stays between jobs. So a job
can read and change the files of a different project in the VM, and it can
read the GitHub token of a job that runs at the same time. Each job works only
in its own folder, but nothing in the VM makes it do so. Use one Groundcrew
installation only for projects and agents that can see each other.

**The open port.** `compose.yml` publishes port 8093 of the Docker host. The
broker listens on it only while there is a Mac that joined, a Mac of `.env`, or
an open join code. Four requests need no token: `join.sh`, the install script,
the program `gc-host` (they have no secret), and the exchange of a join code.
Each other request needs a good token; a wrong token gets "refused" and one log
line in the broker. At most 128 connections with no token are open at the same
time, and each has a time limit; one more ends the oldest one, so a Mac can still
connect. Strangers who open very many connections each second can keep a new
connection out; the connection that a Mac has already stays. Open the port only
to the network where the Macs are (`GC_MACOS_BIND`, below). Do not open it to the
internet.

## Network options

The Mac must reach one TCP port of the Docker host. The Docker host does not
need to reach the Mac.

| Case | Broker address for the Mac | `GC_MACOS_BIND` in `.env` |
|---|---|---|
| **Same computer**: Docker runs on the Mac that has Tart | `127.0.0.1:8093` | `127.0.0.1` |
| **Same LAN** | `<name or address of the Docker host>:8093`, for example `docker-host.local:8093` | The default (`0.0.0.0`), or the LAN address of the Docker host |
| **Mesh network** (optional), for example Tailscale or WireGuard, when the Mac is on a different network | `<mesh name or mesh address of the Docker host>:8093` | The mesh address of the Docker host |

Notes:
- A mesh is an option, not a requirement. With a mesh, install the mesh
  program on the Docker host and on the Mac in the usual way; the host agent
  then uses it as a normal network. If your mesh has access rules, permit
  the Mac to reach TCP port 8093 of the Docker host, and no more.
- macOS has a "Local Network" permission. It stops the LAN connections of a
  program of the user until a person permits it on the screen. The install
  of the old way makes a **system service** by default, which does not need
  this permission. The join command makes a service of the user, as the option
  `--user-service` of the install script. Then the program is in the app
  `~/Applications/Groundcrew Host.app`, and you must permit "Groundcrew
  Host" on the screen of the Mac: answer "Allow" to the question about
  devices on local networks, or use System Settings, Privacy & Security,
  Local Network. If not, the log shows "no route to host" or a failed name
  lookup. The permission is not necessary for `127.0.0.1`. (A program that
  is not in an app does not keep this permission: measured on one Mac.)
- If the Docker host has a firewall, permit TCP 8093 from the Macs.

## Add a Mac

You need: a Mac with Apple silicon and macOS 13 or later, Tart on it
(`brew install cirruslabs/cli/tart`), and free disk space for the VM image and
the build VMs (150 GB or more). The join needs no copy of this repository on the
Mac and no admin password.

1. **In the portal**, open the page Setup and select "Add a Mac" in the part "A Mac
   for iOS tests", or open the page Machines and select "Add a Mac". Give the name of
   the Mac (a-z, 0-9, `-`), the agents that can send macOS jobs, and the address
   of the Docker host as the Mac sees it. With Multica, the page shows your agents
   of Multica; with no Multica, it shows `claude` and `codex`. Then the page shows
   one command with a join code. The code is good one time, for 30 minutes, and
   the page shows its end time. Only the window that made the command shows it.
   After the end time, select "New code".
2. **On the Mac**, run the command. Run it as the user who will own the VMs, and
   not with `sudo`. This user must be signed in on the screen of the Mac.

   ```sh
   curl -q --noproxy '*' -fsSk --pinnedpubkey 'sha256//<public key>' https://<address>:8093/join.sh | bash -s -- <code>
   ```

3. macOS can ask if "Groundcrew Host" can find devices on your local network.
   Select "Allow".

This needs no start of the broker, and no job stops.

**With no portal.** On a computer that cannot open the portal, this command on the
Docker host prints a new join command for a Mac that is in the list. The code
before it ends. An agent can also use it, if the person has given SSH access to
the Mac. If you cannot add the Mac in a portal, use
[the old way](#the-old-way-scriptsadd-macsh).

```sh
sh scripts/onboard.sh mac-join <name>
```

What the command does on the Mac:

1. It checks the Mac: macOS, Apple silicon, not root, Tart, a session on the
   screen, and the free disk space. It stops below 110 GB and gives a note below
   150 GB. When the source image of the VM image is on the Mac already, it stops
   below 20 GB. When the VM image is there, it does not check the disk. The
   values of `~/.config/gc-host/vm-image.env` count
   ([step 3](#3-on-the-mac-build-the-vm-image)).
2. It gets the host agent and its install script from the broker. No file comes
   from a different server.
3. It changes the code for the token of this Mac, and installs the host agent as
   a service of your user (the files are in [step 4](#4-on-the-mac-install-the-host-agent)
   of the old way).
4. It removes its temporary folder with the join file.

A check that fails does not use the code. Correct the cause and run the same
command again.

#### What Groundcrew does then

When the Mac is connected, Groundcrew checks it. There is no step for you. The
page Setup and the page Machines show each step:

1. **The VM image.** The host agent builds it, if the Mac does not have it. This
   can take an hour or more. The Mac gets no job of an agent before the image is
   there. You can also build it by hand (see
   [step 3](#3-on-the-mac-build-the-vm-image)); then Groundcrew waits for that
   build and starts none.
2. **The first job**, `xcodebuild -version`, with no code. It proves that a build
   VM starts.
3. **The first test**: the sample test plan `macos/sample/plan.yml` of this
   repository, with one UI test and one Maestro flow. It proves that a Simulator
   starts and that the film of a test comes back. You can see the film on the page.

The build and the jobs continue when the broker starts again. When the Mac sleeps
or has no network, the check continues when it is online again. When a step fails,
the page shows the cause and the last lines of the job. Correct the cause, then
select "Try again".

The sample app is a part of Groundcrew and goes to the Mac with the job. The check
needs no GitHub and no token.

**An old host agent** cannot build the image or tell its state. Its jobs work as
before. The step of the image is done when a job passed on this Mac. If not, it
fails, and the text tells you to update the host agent (join again, below).

**A Mac of `.env`** gets no check by itself, because it was here before. To start
it, select "Start the check" on the page Machines.

#### Change or remove a Mac

The page Machines shows, for each Mac, its agents, the size of its build VM, its
limits, the steps of its check and the film of its last sample test.

- **Change** changes the agents and the limits. An empty field uses the default,
  or, for a Mac of `.env`, the value of `.env`. A change needs no start of the
  broker and stops no job (the rules are in
  [Macs in `.env` and Macs in the list of the broker](#macs-in-env-and-macs-in-the-list-of-the-broker)).
- **Check again** does the check of a complete Mac one more time. It uses the build
  VM that is on the Mac, also one from before a new VM image or from a different
  Groundcrew (`--replace`). To check with a new build VM, first delete the old one
  on the Mac when no job runs (`tart list`, then `tart delete gc-...`).
- **Remove** asks first. Then the Mac, its token, the results of its check and its
  film go away. A Mac on which a job runs stays: wait for the job, or cancel it.
  See also [Remove](#remove).
- A Mac of `.env` has no "Remove". When the page has values for it, "Use the values
  of .env" removes only these values.

**Join again.** A new version of the host agent, a new address or a lost token:
make a new command (`mac-join`, or "New code" in the portal) and run it on the
Mac. The old host agent works until the new one connects. The first connection
with the new token ends the old token. If no host agent uses the new token in 24
hours, the new token ends and the old one stays good at the broker. But the Mac
has only the new token then, so it must join one more time. A token of `.env`
(`secrets/hosts_tokens`) always stays good.

A Mac that joins the same Groundcrew again keeps its settings: the name of the VM
image, `TART_HOME`, the path of the Tart program, and the log folder of the VMs.
If the command cannot read one of them, it stops before it changes something. The
name of the Mac and the address come from the new command. The new host agent has
no mesh network: a Mac with a mesh build connects over the LAN after the join, and
the command says this. Other changes that you made by hand in the service file are
not kept.

While the old host agent stops (up to 40 seconds), the command ignores Ctrl-C and
a terminal that closes. Such a stop would leave the Mac with no host agent.

Options, after the code: `--replace` (the Mac has the host agent of a different
Groundcrew, or your Groundcrew has a new certificate), `--base-image <name>` (a
different name for the VM image). When `TART_HOME` is set, the service uses the
same value. With `--replace` for a different Groundcrew, the settings of the old
host agent are not kept.

**On the Mac, later:** the install keeps a copy of its script.

```sh
bash ~/.config/gc-host/install-host-agent.sh --status
bash ~/.config/gc-host/install-host-agent.sh --uninstall
```

**With SSH**, the login keychain is locked. Open it first, or the join command stops before
it uses the code: `security unlock-keychain ~/Library/Keychains/login.keychain-db`.

**Do not mix the two ways on a new installation.** `scripts/add-mac.sh` makes
its own certificate in `secrets/`, and the broker uses that one from its next
start. Then each Mac that joined before must join again. The broker log says
this. An installation that has the certificate of `scripts/add-mac.sh` already
can use the portal for more Macs with no problem.

## The old way: `scripts/add-mac.sh`

This way stays for installations that have their Macs in `.env`, for a Mac
that must have a **system service** (it starts with the Mac, with no sign-in),
and for you if you cannot add the Mac in a portal.
Each change needs a start of the broker.

You need: a Mac with Apple silicon, Tart on it
(`brew install cirruslabs/cli/tart`), free disk space for the VM image and
the build VMs (plan for 150 GB or more), and a copy of this repository on
the Mac.

### 1. On the Docker host: add the Mac

From the repository root. `<name>` is your label for the Mac (a-z, 0-9, `-`).

```sh
docker run --rm -v "$PWD":/gc -w /gc alpine:3 sh scripts/add-mac.sh <name> --broker <broker address for the Mac>
```

The script makes the certificate (the first time), generates the token of this
Mac, writes only its SHA-256 hash to `secrets/hosts_tokens`, removes any legacy
`secrets/mac_<name>.join`, sets `GC_MACOS_HOSTS` in `.env`, and prints the join
block **once** to stdout (never saved in `secrets/`). Save it to a temporary
file on the Mac, run `install-host-agent.sh`, and delete the temporary file.
A second run without `--new-token` keeps the existing hash and prints no token.

## Unlock service on the Mac running Groundcrew

When Groundcrew itself runs on a Mac, `groundcrew install`, `groundcrew update`,
and `groundcrew unlock --setup` store the secret store master key in the macOS
login keychain via built-in `/usr/bin/security` (with `-T /usr/bin/security` so
other programs are refused and `/usr/bin/security` never pops up an approval
dialog) and verify it by reading it back. A LaunchAgent
(`~/Library/LaunchAgents/dev.groundcrew.unlock.<id>.plist`) checks every 30
seconds and automatically unlocks Groundcrew after a Mac restart or outer
container restart once you sign in. When the repository is in a container with its own
Docker engine, the LaunchAgent finds the container that has this folder as a mount
(`docs/install.md`, "Unlock, recovery, and moving computers"). If the keychain is locked, the portal says
so and the LaunchAgent retries every 30 seconds without showing a dialog.
To unlock manually or recover on a new Mac, run `groundcrew unlock` or
`groundcrew unlock --recovery`.

### 2. On the Docker host: say which agents can send jobs, and start

In `.env`, write the names of the agents, with commas. The value `all` permits
each agent:

```
GC_MACOS_JOB_AGENTS=<agent name>,<agent name>
```

Then start the broker with the two compose files, when no run is active:

```sh
docker compose -f compose.yml -f compose.macos.yml up -d --force-recreate broker
```

Use the two `-f` options in each later `docker compose` command also. If you
do not want to type them, add this line to `.env`:
`COMPOSE_FILE=compose.yml:compose.macos.yml`.

You can also change the agents and the limits on the page Machines of the portal. The
page has priority over `.env`, and it needs no start of the broker.

The other settings (`GC_MACOS_BIND`, `GC_MACOS_PORT`, `GC_MACOS_VM_CPU`,
`GC_MACOS_VM_MEMORY_MB`, `GC_MACOS_HOST_MEMORY_MB`, `GC_MACOS_VM_DISK_GB`,
`GC_MACOS_HOST_DISK_GB`, `GC_MACOS_HOST_JOBS`, `GC_MACOS_HOST_PLANS`,
`GC_MACOS_TEST_LANES`) are at the top of
`compose.macos.yml`.

The CPU, memory and disk values are for a **new** build VM: the host agent
sets them when it makes the VM from the base image. A VM that exists keeps
its values. To change one, stop the VM when it has no job, and run `tart set
<VM> --memory <MB>` or `tart set <VM> --disk-size <GB>` on the Mac. Tart only
makes a disk bigger, and macOS in the VM makes its volume bigger at the next
start. The disk setting needs a host agent from this version or a later one;
an older host agent makes the VM with the disk size of the base image.

#### More than one job on a Mac

This part is about `macos-run submit`. For test plans, see "More than one
test plan at the same time".

The default is one job at a time for each Mac. `GC_MACOS_HOST_JOBS` permits
more jobs at the same time in one build VM, for example
`GC_MACOS_HOST_JOBS=studio=2` (2 jobs on the Mac `studio`; the limit is 4).
The rules:

- The jobs of all agents and workspaces can run together: a Mac has one
  build VM for all.
- Two jobs of the **same issue** do not run together in one VM: they use the
  same work folder, and each job makes that folder clean.
- A free Mac comes first. A job goes into a VM that has a job only when no
  Mac is free.
- The queue stays fair. When a test plan waits for a Mac, a later command
  does not go into the VM that is in use, and the other way round.

Each job gets its number in the VM as `GC_JOB_SLOT` (1, 2, ...). The jobs in
one VM use the same memory, CPUs, disk and Simulator service. A job script
must use a Simulator of its own (for example with `GC_JOB_SLOT` in its
name), and it must not shut down or erase all Simulators. Give the build VM
more memory when you permit more jobs.

**Do a test with your real jobs before you use this.** macOS has a limit of
processes for each user, and the limit depends on the memory of the VM
(about 1333 with 8 or 10 GB). A job with two Simulators can use more than
800 processes. Two such jobs in one VM go above the limit, and each of them
fails with "posix_spawn failed: Resource temporarily unavailable". The
process line in the job log (see "The queue") shows how near a job is to
the limit.

### 3. On the Mac: build the VM image

```sh
bash macos/vm-image/build-image.sh
```

The versions are in `sandbox/internal/hostlink/vmimage/config.env`: the source
image (it gives macOS, Xcode and the Simulators), the Homebrew tools with a
JDK, Maestro and the Simulator runtimes to download. Read that file first. To
use other values on this Mac, for example the source image version that you
want, write them in `~/.config/gc-host/vm-image.env`:

```
SOURCE_IMAGE=ghcr.io/cirruslabs/macos-tahoe-xcode:<version>
```

A value from the environment wins over this file, and this file wins over
`config.env`. The build downloads many GB and can take an hour or more. It
does not start with less than 110 GB of free disk space (`MIN_FREE_GB`), or
less than 20 GB when the source image is on the Mac already. The build stops the
automatic clean-up of Tart (`TART_NO_AUTO_PRUNE`), so it deletes no other image
from the cache of Tart. The result is the local Tart VM `groundcrew-macos-base`.

**The host agent can also do this build**, when the broker asks for it. It uses
the scripts inside the program and the same `vm-image.env`, and it makes the
image with the name in its configuration (`base_image`). The output is in
`~/Library/Logs/groundcrew/image-build.log`, and the state of the build is in
the folder `image-build` next to it. The build continues when the broker or
the host agent starts again. A restart of the Mac stops it; the next request
starts it from the beginning. The host agent stops a build that gives no
output for 2 hours.

Only one build runs at a time: `build-image.sh` stops with a message when a
build of the host agent runs, and the host agent starts no build when
`build-image.sh` runs.

### 4. On the Mac: install the host agent

Step 1 printed the join block one time. Save it on the Mac in a file that only you can
read, for example `mac_<name>.join`, and move it in a private way (for example `scp`, or
AirDrop). An older version wrote this file into `secrets/` on the Docker host. Then:

```sh
bash macos/install-host-agent.sh /path/to/mac_<name>.join
```

This one command:
1. gets the program: it uses `sandbox/bin/gc-host` if it is there; if not,
   it builds it with Docker on the Mac, or with Go if the Mac has no Docker.
   If the Mac has none of the two, build it on the Docker host and give it
   with `--binary`:
   `docker run --rm -v "$PWD":/gc -w /gc golang:1.26.12 sh macos/build-host-agent.sh`
2. writes the configuration to `~/.config/gc-host/`, and the token to the keychain;
3. installs the launchd service `dev.groundcrew.gc-host` (it asks for the
   admin password one time, for the system service);
4. waits for the connection and prints the state of the service and the last
   log lines.

Then delete the join file on the Mac: it has the token.

Options: `--broker host:port`, `--binary`, `--tart-bin`, `--base-image`,
`--log-dir`, `--user-service`, `--print` (shows the files and changes nothing).
They are at the top of the script. If `TART_HOME` is set when you run the install,
the service uses the same value. A new install writes the default of each option
that you do not give.

### 5. Check

- On the Mac: `bash macos/install-host-agent.sh --status`. The log is
  `~/Library/Logs/groundcrew/gc-host.log`; a good line is
  `host agent: connected to the broker at ... as <name>`.
- On the broker page, the Mac shows as connected.
- In a sandbox of an agent in `GC_MACOS_JOB_AGENTS`: `macos-run help`, then
  a small job from the folder of a repository whose origin is on GitHub, for
  example `macos-run submit -- xcodebuild -version`. The result is in
  `.macos-jobs/<job ID>/` in the work folder.

### Later changes

| Change | What to do |
|---|---|
| A second Mac | Steps 1, 3 and 4 with a new name, then start the broker again (step 2). The order of the names in `GC_MACOS_HOSTS` must stay: the script keeps it. |
| A new version of the host agent | Delete `sandbox/bin/gc-host`, then step 4 again. |
| A new token for a Mac | Step 1 with `--new-token`, start the broker again, step 4 again. |
| A new Xcode or new tools | Change `~/.config/gc-host/vm-image.env` on the Mac, then step 3 again. Build VMs that exist keep the old image; delete them in Tart (`tart delete gc-...`) when no job runs, and the next job makes a new one. |

### Macs in `.env` and Macs in the list of the broker

The broker knows its Macs from two places:

- **`.env` and `secrets/hosts_tokens`** (the steps above). The broker reads
  them at its start.
- **The list of the broker**, the file `/work/home/.settings/macs.json`
  (`--macs-file`) on the volume of the key homes. The portal adds, changes and
  removes the Macs of this list while the broker runs (see [Add a Mac](#add-a-mac)).

The list has these values for each Mac: the name, the SHA-256 of the token, the
address of the Docker host for the join command, the agents that can send jobs (names, or `all`), the CPUs, memory and disk of
a new build VM, and the limits for jobs, test plans and devices. A value that
is 0 is not set.

The rules:

- The Macs of `.env` come first, in the order of `GC_MACOS_HOSTS`. Then come
  the Macs of the list, in the order in which they were added.
- A Mac can be in the two places. Then a value of the list wins, a value that
  is not set comes from `.env`, and the two tokens are good. When you remove
  the Mac from the list, it has the values of `.env` again.
- A token in `secrets/hosts_tokens` is good only for a name in
  `GC_MACOS_HOSTS`. The broker log names the others at the start.
- An agent can send jobs when it is in `GC_MACOS_JOB_AGENTS`, or when one Mac
  of the list has it. It can send them to all Macs: the names do not select a
  Mac. A change is good for the next run of the agent. The agent gets the skill
  `macos-run` when a Mac is in `.env` or after the first join of a Mac.
- A new limit is for the next jobs. A new CPU, memory or disk value is for the
  next **new** build VM. These changes stop no job.
- After a second join, the first connection with the new token ends the
  connection of the host agent with the old token. A job
  that runs continues in the VM, and the broker follows it again when the Mac
  connects with the new token (in 10 minutes at most). But when the connection
  ends while the broker copies the artifacts, the job can fail.
- The broker does not remove a Mac while a job runs on it. A Mac that is
  removed loses its connection. Its build VM stays in Tart, and it stays on if
  it was on: stop it on the Mac (see [Remove](#remove)).
- The state folder of a Mac of the list is `/work/home/.tart/<name>`. Only the
  first Mac of `.env` has the folder `/work/home/.tart`.

When the broker cannot read the file, it gives the file the name
`macs.json.bad` and starts with the Macs of `.env` only. The broker log says
this, and it names each job that ran on a Mac that the broker does not know
now. Such a job ends as failed.

When only one Mac in the file has a value that is not good, the broker uses the
other Macs, makes the copy `macs.json.bad`, and says this in the log.

## Problems

| What you see | What to do |
|---|---|
| The join command says "public key does not match pinned public key" | The server at this address is not your broker, or its certificate changed. Make a new command in the portal, and look at the address. Nothing ran on the Mac. |
| The join command says "Failed to connect" | Is the address right? Is the code still open? With no Mac, the port is closed when the code ends: make a new command. Firewall? Is `GC_MACOS_BIND` in `.env` the right network? |
| The join command says "this code is wrong, was used, is too old (30 minutes), or ended after too many bad codes" | Make a new command. Nothing on the Mac changed. |
| The join command says "has a new certificate" | The certificate of your Groundcrew changed, for example after a new install or the first `scripts/add-mac.sh`. Run the command again with `--replace` at the end. The code is still good. If you do not know why it changed, find the cause first. |
| The log says "no connection to the broker" | Is the address right (`nc -vz <host> 8093` on the Mac)? Firewall? With a service of the user and "no route to host": the Local Network permission. |
| The log says "the broker refused the name or the token" | A Mac of the portal: make a new command and run it on the Mac. A Mac of `scripts/add-mac.sh`: the broker reads the token table only at its start, so start it again. If that does not help, make a new token (step 1 with `--new-token`) and install again. A second Mac with the same name is also refused. |
| The log says "the certificate of the broker is not the configured one" | The certificate changed. A Mac of the portal: join again. A Mac of `scripts/add-mac.sh`: run step 1 again (it writes the new fingerprint to the join file) and install again. |
| The build of the VM image fails | The cause is at the end of `~/Library/Logs/groundcrew/image-build.log` on the Mac. After the correction, select "Try again" on the page. |
| The check says "The Mac gives a fault each time that Groundcrew asks for its VM image" | The host agent cannot start the build, or cannot read the VMs of Tart. The text has the cause. Correct it on the Mac. Then the check continues, or select "Try again". |
| The check says "This Groundcrew does not have the files of the sample test" | The broker image is not complete. Run `sh scripts/onboard.sh update`. |
| The log of the host agent says that it waits for the keychain | The login keychain is locked. Sign in on the screen of the Mac, or run `security unlock-keychain ~/Library/Keychains/login.keychain-db`. |
| The log says that the keychain has no token | Somebody deleted the item. Select "New code" on the page Machines and run the new command on the Mac. |
| A job fails with "no base image" | Build the VM image (step 3), or give the right name with `--base-image`. |
| A job fails with "VM ... did not start" | macOS permits two macOS VMs at the same time on one Mac. Stop a different VM. |
| The broker does not start: "no host agent token for the Mac ..." | `GC_MACOS_HOSTS` has a name that is not in `secrets/hosts_tokens`. Run step 1 for that name. |

Start the service again by hand:
`sudo launchctl kickstart -k system/dev.groundcrew.gc-host` (system
service) or `launchctl kickstart -k gui/$(id -u)/dev.groundcrew.gc-host`
(service of the user). A VM that is on stays on.

## Remove

One Mac:

1. On the Mac: `bash ~/.config/gc-host/install-host-agent.sh --uninstall` (or
   `macos/install-host-agent.sh` in a copy of the repository). It stops and
   removes the service, the program, the configuration and the token. It
   does not delete VMs or logs.
2. On the Mac, if you do not want the VMs: `tart list`, then for each
   `gc-...` VM and for the image: `tart stop <name>; tart delete <name>`.
   The logs are in `~/Library/Logs/groundcrew`.
3. A Mac of the portal: remove it in the portal. Its token ends at once. The
   broker does not remove a Mac while a job runs on it.

   The results of its check and the film go away also.

   A Mac of `scripts/add-mac.sh`, on the Docker host:
   `docker run --rm -v "$PWD":/gc -w /gc alpine:3 sh scripts/add-mac.sh --remove <name>`,
   then start the broker again. Until the broker starts again, the old token
   is still good.

The full module: do the steps above for each Mac. Then start Groundcrew with
`compose.yml` only (`docker compose up -d`; remove the `COMPOSE_FILE` line
from `.env` if you added it). With no Mac, the broker does not listen on port
8093. You can delete
`secrets/hosts_cert.pem`, `secrets/hosts_key.pem`, `secrets/hosts_tokens`,
`secrets/mac_*.join` and the `GC_MACOS_*` lines in `.env`.

## Known limits

- **Not verified on a Mac in this form** (see the top and the list below).
- **Apple silicon only**, and macOS permits **two macOS VMs** at the same
  time on one Mac. The broker uses one VM place on each Mac. The default is
  one job at a time for each Mac, and more jobs wait in the queue.
  `GC_MACOS_HOST_JOBS` permits more jobs in the VM, but only the jobs of one
  agent (see "More than one job on a Mac").
- **The build VM can reach your LAN.** The host agent starts VMs with the
  default network of Tart. Tart has an option for a closed network
  (Softnet), but the host agent does not use it, and there is no setting for
  it yet. If this is a problem, put the Mac on a network of its own.
- **Repositories come from GitHub only**, and the base commit of a job must
  be on GitHub (the patch carries the changes that are not pushed).
- **No signing.** A job has no signing keys; a signed build and an upload to
  the App Store belong in your CI.
- **The name of an agent comes from its task platform.** The adapter gives it. The
  tasks of `groundcrew run` need no name: select "Claude Code" or "Codex" for the
  Mac in the portal. For other runs, use the `agent_name` of the run, the agent ID
  of the run key, or `all`. An agent of a platform that is not Multica has the
  name of the platform before it, for example `github-issues/reviewer`.
- **The wake-up after a job needs a task platform.** With an adapter for Multica or
  GitHub issues, an agent sends a job and ends its turn; the adapter wakes the agent
  when the jobs of the issue are done, or some minutes after one failed. A run with no wake-up (for example a task of
  `groundcrew run`) waits for the result with `macos-run wait <ID>`; the
  text of `macos-run submit` says which of the two applies.
- **Clean-up of build VMs.** The broker stops a build VM that is idle. It
  deletes a build VM only when a task platform gives it the state of the issue.
  Without one, old build VMs stay on the Mac until you delete
  them. A job erases the Simulators and removes old job folders in the VM
  when the free disk space is below 15 GiB (see "The queue").
- **A Mac that is not connected gets no job.** A job in the queue waits until
  a Mac connects. When the connection breaks during a job, the job continues in
  the VM, and the broker follows it again when the Mac connects in 10 minutes
  (see "A job does not depend on a connection"). When the connection breaks
  while the broker copies the artifacts, the job can fail.
- **The broker reads `.env` and the token table only at its start.** Each add,
  remove or new token there needs a restart of the broker. A Mac of the portal
  needs no restart.
- **The source image of the VM image is an example** with no fixed version
  (`sandbox/internal/hostlink/vmimage/config.env`). It must have Xcode, Homebrew, the Tart
  guest agent, and a user with sudo and no password.
- **A host agent with a built-in Tailscale node** is in the code
  (`sandbox/meshhost`), but this module does not build or install it. Use
  the mesh program of the operating system (see Network options).

## What is verified

Done with no Mac and no VM:

- `sh -n` or `bash -n` and `shellcheck` on each script: no finding.
- `scripts/add-mac.sh` ran in an `alpine:3` container on an empty test
  folder: add two Macs, run again, new token, list, remove, bad name, bad
  address. The token table, the join file and the `.env` line were correct,
  and the hash in the table was the SHA-256 of the token.
- `docker compose config` with `compose.yml` alone, with `compose.macos.yml`,
  and also with `adapters/multica/compose.yml`: the files merge, and the port for the
  Macs is there one time.
- The join command with the image of the broker, the real scripts and the real
  `curl`, in a container with bash 3.2 and with fake programs of macOS
  (`uname`, `tart`, `launchctl` and others): a join, the same code again, a
  second join, and a wrong pin (`curl` stopped, and nothing ran). The test
  `scripts/test/join_test.sh` does the checks of the Mac, one at a time.

Done on 19 December 2026 on one Mac (Apple silicon, Tart 2.40.1), with the
test broker in a Docker engine on the same Mac. The numbers are the steps of
[Test on a real Mac](#test-on-a-real-mac):

- 1, 2: `--print`, and the build of `gc-host` in a Go container
  (`macos/build-host-agent.sh`).
- 4: the install with `--user-service`. The host agent connected to the
  broker. macOS did not show the Local Network question on this Mac; the
  first tries failed with "no route to host" for some seconds, then the
  connection was good.
- 5: `--status`, a second install over the first with a different broker
  address, `--uninstall` (no service, no program, no token stayed), and a
  new install.
- 6: `macos/vm-image/build-image.sh` with a source image of Cirrus Labs
  (macOS with Xcode) and the default tools. All checks at the end passed.
- 7: jobs from a task of `groundcrew run` in a sandbox: `xcodebuild
  -version` passed (39 seconds, the first start of the build VM included);
  a job with a change that was not committed and an artifact gave the
  artifact file back with the change in it; a job was cancelled.
- 8: three jobs at the same time from one agent: one ran, the others
  waited.
- 9: a broker stop during a job: the job got the result "failed" with the
  text "the broker stopped during the job; send the job again", and the host
  agent connected again. (This was before a job continued in the VM; see "A
  job does not depend on a connection".)
- 10: a wrong certificate fingerprint and a wrong token: no connection,
  with a clear log line on each side.

This test found two faults that are corrected: a macOS job was only for an
issue run of the Multica adapter, and a broker stop left the result of a
job as "running".

Not verified:

- The join command on a real Mac, with the Local Network question after a second
  join. In a virtual Mac with macOS 26 (`scripts/test/mac_real.sh`) the join command,
  the token in the keychain, the system service and the uninstall work.
- 3: a start of a real Mac with no login.
- 11: what a build VM can reach on the LAN.
- A Mac that is a different computer than the Docker host, and the mesh
  option.
- A real build of an app with a Simulator.
- The build of the VM image by the host agent, and an image with Maestro and
  the JDK. The tests of the code do the build with a fake `tart` program.
- The check of a new Mac: the first job and the sample test with its film. The
  tests of the code use the real host agent with a fake `tart` program, and a
  local git repository.

## Test on a real Mac

0. Add the Mac in the portal and run the join command. Then run it again with
   the same code: a clear text, and the host agent stays connected. Then join
   again with a new code. The check of the Mac must build the image, pass the
   first job and the first test, and show the film in the portal. During the
   build, start the broker again, and let the Mac sleep for some minutes.
1. `bash macos/install-host-agent.sh <join file> --print`: the configuration
   and the service file look right.
2. Build the program (step 4 does it) and see `~/.local/bin/gc-host version`.
3. Install with the default (system service). The script must show
   "connected". Start the Mac again with no login: the Mac must connect.
4. Install with `--user-service` on a LAN: see the Local Network question,
   and the connection after you permit it.
5. `--status`, a second install over the first (an update), then
   `--uninstall`: no service, no program and no token stay.
6. Build the VM image with the source image that you want. All the checks at
   the end must pass, and `bash -lc 'command -v gh xcodebuild'` must work in
   the VM.
7. Send one job from a repository folder in a sandbox
   (`macos-run submit -- xcodebuild -version`),
   then a real build with an artifact, then a job that you cancel.
8. Send two jobs at the same time: the second one waits, then runs. With
   `GC_MACOS_HOST_JOBS=<name>=2`, two jobs of one agent for two different
   issues must run at the same time on that Mac, with `GC_JOB_SLOT` 1 and 2.
9. Stop the broker during a job: the job fails, and the host agent connects
   again when the broker is back.
10. A wrong token and a wrong certificate fingerprint: the host agent must
    stay not connected, with the right log line.
11. From a build VM, try to reach a computer on your LAN, so that you know
    what the VM can reach on your network.
