package broker

import "strings"

// A Linux job uses the script of a macOS job (jobScript) with the parts below.
// Two things are different. The machine is not a VM that the broker controls, so
// what a job leaves in Docker stays there. And a container can write files as
// root into the work folder.

// osLinux is the system of a Linux machine and of its jobs. A Mac and a macOS
// job have no value: the files from before the Linux machines have none.
const osLinux = "linux"

// linuxCheckCmd is the check job of a new Linux machine: the jobs need Docker.
const linuxCheckCmd = "docker version"

const (
	// linuxGit lets git read the repositories of the project with the token of
	// the job. The token is only in the environment.
	linuxGit = `export GIT_TERMINAL_PROMPT=0
if [ -n "$GH_TOKEN" ]; then
  export GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=credential.https://github.com.helper GIT_CONFIG_VALUE_0= GIT_CONFIG_KEY_1=credential.https://github.com.helper
  export GIT_CONFIG_VALUE_1='!f() { test "$1" = get && echo username=x-access-token && echo "password=$GH_TOKEN"; }; f'
fi`

	// linuxOwn is a shell function that gives the files below $1 back to the user
	// of the job.
	linuxOwn = `_own() {
  [ -d "$1" ] && [ -n "$(find "$1" ! -user "$(id -u)" -print -quit 2>/dev/null)" ] || return 0
  _to="$(id -u):$(id -g)"
  sudo -n chown -Rh "$_to" "$1" 2>/dev/null || docker run --rm -v "$1:/w" busybox:1 chown -Rh "$_to" /w >/dev/null 2>&1 ||
    echo "== linux job: some files in $1 are of a different user, and their owner cannot change"
}`

	// linuxBefore keeps the IDs of the containers and networks from before the
	// command. With no good answer of Docker there is no file, and linuxAfter
	// then removes nothing.
	linuxBefore = `_docker_ids() { docker ps -aq --no-trunc 2>/dev/null && docker network ls -q --no-trunc 2>/dev/null; }
_ids="$J/tmp/$ID.docker"
if ! _docker_ids > "$_ids"; then : > "$_ids"; fi`

	// linuxAfter removes the containers and networks that the command left. It
	// does nothing while a different job runs: they can be of that job.
	linuxAfter = `if [ -s "$_ids" ] && [ -z "$(_vm_active)" ]; then
  _new=$(_docker_ids | grep -Fxv -f "$_ids")
  if [ -n "$_new" ]; then
    docker rm -fv $_new >/dev/null 2>&1; docker network rm $_new >/dev/null 2>&1
    echo "== linux job: removed the containers and networks that the job left"
  fi
fi
rm -f "$_ids"
_own "$W"; _own "$OUT"`

	// linuxPrune removes the images that no container uses and the build cache,
	// when the disk has less than 15 GiB (as vmDiskGuard, which then removes old
	// work folders). A volume with a name stays: it can have a module cache.
	linuxPrune = `_free=$(df -Pk "$HOME" 2>/dev/null | awk 'NR==2 {print $4}')
if [ -n "$_free" ] && [ "$_free" -lt "${GC_VM_MIN_FREE_KB:-15728640}" ] && [ -z "$(_vm_active)" ]; then
  docker image prune -af >/dev/null 2>&1; docker builder prune -af >/dev/null 2>&1
  echo "== linux job: low disk: removed the unused Docker images and the build cache"
fi`
)

// systemParts gives the parts of jobScript that are different for each system:
// before the sync of the repository, before the command and after it.
func systemParts(system string) (prepare, before, after string) {
	if system != osLinux {
		return vmSimClean, "", ""
	}
	return strings.Join([]string{vmActive, linuxGit, linuxOwn, `_own "$W"`, linuxPrune}, "\n"), linuxBefore + "\n" + linuxUse, linuxAfter
}

// logWords gives a script, or a line of a job log, the mark of a job for this
// system.
func logWords(system, text string) string {
	if system != osLinux {
		return text
	}
	return strings.ReplaceAll(text, "== macos job", "== linux job")
}

// linuxWords are the words for a Linux machine in the texts about a Mac. The
// queue, the join and the check are the same for the two, so each text is there
// one time.
var linuxWords = strings.NewReplacer(
	"macOS job", "Linux job",
	"The Mac", "The Linux machine", "the Mac", "the Linux machine", "this Mac", "this Linux machine",
	"A Mac", "A Linux machine", "a Mac", "a Linux machine",
	"the build VM", "the Linux machine", "the VM", "the Linux machine")

// says gives a text about a Mac for a computer with this system.
func says(system, text string) string {
	if system != osLinux {
		return text
	}
	return linuxWords.Replace(text)
}

// jobWord names a job of this system for the log.
func jobWord(system string) string { return says(system, "macOS job") }
