# shellcheck shell=sh
# shellcheck disable=SC2154,SC2034 # State and image names are shared with onboard.sh.
# The setup image owns the pinned rows, the previous files and the skip list.
# It never accepts a path, version or address from the broker.
program_word() {
  case "$1" in
    update|auto-update|programs) [ -z "$2" ] ;;
    works|return|retry)
      case "$2" in ""|*[!a-z]*) return 1 ;; esac
      sh scripts/programs.sh --list | grep -qxF "$2" ;;
    *) return 1 ;;
  esac
}

inventory() {
  sh scripts/programs.sh --rows "$(engine_arch)" | awk '{print $1, $2}'
}

# The helper starts a separate setup container. It can itself disappear when
# the services switch. In one container the first setup image has no address.
portal_job() (
  wait_for_install || exit 0
  image="$(sed -n 's/^GC_SETUP_IMAGE=//p' release.env)"
  if [ "$action" = update ] || [ "$action" = auto-update ]; then
    helper_note running "Checking the signature" "" || exit 1
    out="$state_dir/newest.out"
    rm -f "$out"
    code=0
    if [ "$action" = auto-update ]; then
      if [ -n "$image" ]; then
        docker run --rm -v "$PWD/$state_dir:$PWD/$state_dir:ro" "$image" newest --auto --skip-file "$PWD/$state_dir/release-skip" > "$out" 2>&1 || code=$?
      else
        gc-setup newest --auto --skip-file "$PWD/$state_dir/release-skip" > "$out" 2>&1 || code=$?
      fi
    else
      if [ -n "$image" ]; then
        docker run --rm "$image" newest > "$out" 2>&1 || code=$?
      else
        gc-setup newest > "$out" 2>&1 || code=$?
      fi
    fi
    if [ "$code" != 0 ]; then
      detail="$(tail -n 1 "$out" 2>/dev/null | sed 's/^groundcrew: //')"
      log_text="$(tail -n 16 "$out" 2>/dev/null | cut -c 1-500)"
      rm -f "$out"
      case "$code" in
        10) helper_end failed "REFUSED: ${detail:-No valid signature for release.env.}" "$log_text" ;;
        11) helper_end failed "NOUPDATE: ${detail:-No newer signed release is available.}" "$log_text" ;;
        12) helper_end failed "DECIDE: ${detail:-This release requires your decision before updating.}" "$log_text" ;;
        13) helper_end failed "TEMP: ${detail:-Cannot verify the signature right now.}" "$log_text" ;;
        *)  helper_end failed "${detail:-Cannot check the newest release.}" "$log_text" ;;
      esac
      exit 0
    fi
    image="$(sed -n 's/^GC_SETUP_IMAGE=//p' "$out" | head -n 1)"
    rm -f "$out"
    [ -n "$image" ] || { helper_end failed "REFUSED: Missing setup image digest in signed release.env." ""; exit 0; }
    helper_note running "Getting Groundcrew" "" || exit 1
    docker image inspect "$image" >/dev/null 2>&1 || docker pull -q "$image" >/dev/null || {
      helper_end failed "TEMP: Could not download the signed Groundcrew setup image." ""
      exit 0
    }
  else
    helper_note running "Preparing the update" "" || exit 1
  fi
  if [ -z "$image" ] && is_one; then
    sh scripts/onboard.sh portal "$action" "$name"
  else
    docker run --rm --init -v /var/run/docker.sock:/var/run/docker.sock -v "$PWD:$PWD" -w "$PWD" \
      -e GC_FOLDER="$PWD" --entrypoint sh "$image" scripts/onboard.sh portal "$action" "$name"
  fi
)

portal_install() {
  action="$1" name="$2"
  program_word "$action" "$name" || usage
  log="$state_dir/portal.log"
  exec 8>> "$state_dir/portal.active"
  flock -n 8 || exit 1
  rm -f "$state_dir/helper.phase" "$state_dir/helper.progress" "$state_dir/program-report"
  (
    if [ "$action" = update ] || [ "$action" = auto-update ]; then GC_PORTAL=1 gc-setup update
    else GC_PORTAL=1 sh scripts/onboard.sh change-programs "$action" "$name"; fi
  ) > "$log" 2>&1 </dev/null &
  pid=$!
  while kill -0 "$pid" 2>/dev/null; do
    step="$(cat "$state_dir/helper.phase" 2>/dev/null || echo "Preparing the update")"
    helper_note running "$step" "" || true
    sleep 3
  done
  if wait "$pid"; then
    helper_end "done" "$(inventory)" "$(cat "$state_dir/program-report" 2>/dev/null || true)"
  else
    helper_end failed "$(tail -n 1 "$log")" "$(tail -n 16 "$log" | cut -c 1-500)"
  fi
}

program_phase() {
  [ -z "${GC_PORTAL:-}" ] || printf '%s\n' "$1" > "$state_dir/helper.phase"
}

# Each previous copy is an archive of exactly one installed program and its
# row. Check both before extracting it, also after a long wait for a task.
save_program() (
  mkdir -p "$stage/prev/$1"
  from="$(docker create "$sandbox_image")"
  trap 'docker rm -f "$from" >/dev/null' EXIT
  cd "$stage/prev/$1" || exit 1
  grep "^$1 " ../../current > row
  mkdir -p usr/local/bin usr/local/lib
  docker cp "$from:/usr/local/bin/$1" usr/local/bin/
  if [ -L "usr/local/bin/$1" ]; then docker cp "$from:/usr/local/lib/$1" usr/local/lib/; fi
  tar -cf files.tar usr
  sha256sum row files.tar > sums
  rm -rf usr
)

restore_program() (
  cd "$1" || exit 1
  sha256sum -c sums >/dev/null || exit 1
  rm -rf ../../image/usr/local/bin/"$2" ../../image/usr/local/lib/"$2"
  tar -xf files.tar -C ../../image
)

# is_missing is true when the sandbox does not have the program $1 (see read_sandbox).
is_missing() { case " $late " in *" $1=missing "*) return 0 ;; esac; return 1; }

# A program that does not change keeps its label. One that is missing has none, so the
# next update gets it.
make_candidate() (
  image="$(docker create "$GC_IMAGE_SANDBOX")"
  trap 'docker rm -f "$image" >/dev/null' EXIT
  docker cp "$stage/image/usr/local/." "$image:/usr/local/"
  labels=""
  for p in $(sh scripts/programs.sh --list); do
    case " $changed " in
      *" $p "*) label="$p=$(awk -v n="$p" '$1 == n {print $4}' "$stage/rows")" ;;
      *) label="$(printf '%s\n' "$sums" | tr ' ' '\n' | grep "^$p=" || true)" ;;
    esac
    labels="$labels${label:+ $label}"
  done
  docker commit -c "LABEL groundcrew.programs=\"${labels# }\"" "$image" groundcrew-sandbox:next >/dev/null
)

replace_row() {
  awk -v n="$1" '$1 != n' "$stage/rows" > "$stage/rows.new"
  grep "^$1 " "$2" >> "$stage/rows.new"
  mv "$stage/rows.new" "$stage/rows"
}

prepare_programs() {
  stage="$state_dir/candidate"
  rm -rf "$stage"
  mkdir -p "$stage/image/usr/local/bin" "$stage/image/usr/local/lib" "$stage/prev"
  arch="$(engine_arch)"
  sh scripts/programs.sh --rows "$arch" > "$stage/current"
  cp "$stage/current" "$stage/rows"
  skip="$state_dir/programs-skip"
  touch "$skip"
  cp "$skip" "$stage/skip"
  changed=""
  read_sandbox
  sums="$(docker image inspect -f '{{index .Config.Labels "groundcrew.programs"}}' "$sandbox_image" 2>/dev/null || true)"
  if [ "$program_action" = return ]; then
    changed="$program_name"
    [ -d "$state_dir/programs-prev/$changed" ] || die "There is no previous version of $(program_title "$changed")."
    cp -R "$state_dir/programs-prev/$changed" "$stage/prev/"
    restore_program "$stage/prev/$changed" "$changed" || die "The previous files of $changed failed verification."
    replace_row "$changed" "$stage/prev/$changed/row"
    awk -v n="$changed" '$1==n {print $1,$2}' "$stage/current" >> "$stage/skip"
  else
    program_phase "Downloading the new programs"
    curl -fsSL --max-time 60 --max-filesize 131072 https://github.com/can-can/groundcrew/releases/download/programs/programs.txt -o "$stage/list" || die "Cannot read the program list."
    sh scripts/programs.sh --newer "$stage/list" "$arch" > "$stage/new"
    while read -r p v _; do
      if [ "$program_action" = retry ]; then
        [ "$p" = "$program_name" ] || continue
      elif grep -qxF "$p $v" "$skip"; then continue; fi
      is_missing "$p" || save_program "$p"
      changed="$changed $p"
      replace_row "$p" "$stage/new"
    done < "$stage/new"
    [ -n "$changed" ] || die "No newer program passed the version checks."
    mkdir -p "$state_dir/downloads"
    ln -s ../../downloads "$stage/image/.downloads"
    # shellcheck disable=SC2086
    GC_PROGRAMS="$stage/rows" sh scripts/programs.sh "$stage/image" "$arch" $changed > "$stage/result" || true
    cat "$stage/result"
    # A program that did not come stays as it is. The others change.
    came="" causes=""
    for p in $changed; do
      if grep -qxF "$p ok" "$stage/result"; then came="$came $p"; continue; fi
      cause="$(sed -n "s/^$p failed: //p" "$stage/result" | cut -c 1-200)"
      cause="${cause:-the download stopped}"
      echo "$p download-failed $cause" >> "$state_dir/program-report"
      causes="$causes $(program_title "$p"): $cause."
      replace_row "$p" "$stage/current"
    done
    [ -n "$came" ] || die "No program changed. The parts that came stay for the next try.$causes"
    changed="$came"
  fi
  source_id="$(docker create "$sandbox_image")"
  for p in $(sh scripts/programs.sh --list); do
    case " $changed " in *" $p "*) continue ;; esac
    ! is_missing "$p" || continue
    docker cp "$source_id:/usr/local/bin/$p" "$stage/image/usr/local/bin/"
    [ ! -L "$stage/image/usr/local/bin/$p" ] || docker cp "$source_id:/usr/local/lib/$p" "$stage/image/usr/local/lib/"
  done
  docker rm -f "$source_id" >/dev/null
  make_candidate
  if [ "$program_action" != return ]; then
    accepted=""
    for p in $changed; do
      program_phase "Checking $p in a sandbox"
      answer="$(printf '{"action":"probe","platform":"%s","state":"running"}' "$p" | helper_cmd helper-note)" || die "The broker could not check $p."
      case "$answer" in
        signed|unsigned|local)
          accepted="$accepted $p"
          awk -v n="$p" '$1!=n' "$stage/skip" > "$stage/tmp"
          mv "$stage/tmp" "$stage/skip" ;;
        *)
          case "$answer" in usage-failed|auth-failed) ;; *) answer=failed ;; esac
          if is_missing "$p"; then rm -rf "$stage/image/usr/local/bin/$p" "$stage/image/usr/local/lib/$p"
          else restore_program "$stage/prev/$p" "$p" || die "Cannot restore $p."; fi
          replace_row "$p" "$stage/current" ;;
      esac
      echo "$p $answer" >> "$state_dir/program-report"
    done
    [ -n "$accepted" ] || die "No program passed the sandbox checks. $(cat "$state_dir/program-report")"
    if [ "$accepted" != "$changed" ]; then
      changed="$accepted"
      make_candidate
    fi
  fi
  GC_PROGRAMS="$stage/rows"
  export GC_PROGRAMS
  docker tag groundcrew-sandbox:next "$sandbox_image"
  still=""
  for p in $late; do
    case " $changed " in *" ${p%%=*} "*) ;; *) still="$still $p" ;; esac
  done
  read_sandbox
  echo "$key 0 $(image_id "$sandbox_image")$still" > "$state_dir/sandbox"
  rev="$(sandbox_revision)"
  docker tag "$sandbox_image" "$sandbox_name:${rev%%-*}"
  note_image "$sandbox_image" "$sandbox_name:${rev%%-*}"
  set_env GC_SANDBOX_REV "$rev"
  release_agent
  commit="$(installed_version)"
}

finish_programs() {
  mkdir -p "$state_dir/programs-prev"
  for p in $changed; do
    rm -rf "$state_dir/programs-prev/$p"
    if [ -d "$stage/prev/$p" ] && [ "$program_action" != return ]; then mv "$stage/prev/$p" "$state_dir/programs-prev/"; fi
  done
  mv "$stage/skip" "$state_dir/programs-skip"
  mv "$stage/rows" "$state_dir/current"
  GC_PROGRAMS="$state_dir/current"
  rm -rf "$stage"
  docker rmi groundcrew-sandbox:next >/dev/null 2>&1 || true
}
