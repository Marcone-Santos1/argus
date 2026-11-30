#!/bin/dash
# Argus status hook. Written by `argus install`; do not edit.
# Rules: shell builtins only, nothing on stdout, never fails the agent.
# The state file holds the state, the agent's conversation id, how many
# subagents are running and "1" when the main turn ended while some still
# ran (background agents): the session stays working until the last one stops.
[ -n "$ARGUS_ID" ] || exit 0
case "$ARGUS_ID" in *[!a-z0-9]*) exit 0 ;; esac
f="__STATE_DIR__/$ARGUS_ID"
cur= sid= sub= held=
[ -r "$f" ] && { read -r cur; read -r sid; read -r sub; read -r held; } < "$f"
case "$sub" in '' | *[!0-9]*) sub=0 ;; esac
sub0=$sub held0=$held
case "$1" in
  start)
    new=idle
    # The event's JSON (one line) carries the conversation id, which changes
    # on /resume and /clear. Only this event reads stdin.
    IFS= read -r line
    s=${line#*'"session_id":"'}
    [ "$s" = "$line" ] && s=${line#*'"session_id": "'}
    # Antigravity (agy) names it conversationId.
    [ "$s" = "$line" ] && s=${line#*'"conversationId":"'}
    [ "$s" = "$line" ] && s=${line#*'"conversationId": "'}
    s=${s%%'"'*}
    case "$s" in '' | *[!A-Za-z0-9_-]*) ;; *) sid=$s ;; esac
    sub=0 held=
    ;;
  prompt)
    new=working
    # A count left by an interrupted subagent is cleared, unless background
    # agents were still running when the last turn ended.
    [ "$held" = 1 ] || sub=0
    held=
    ;;
  substart)
    sub=$((sub + 1)) new=$cur
    case "$cur" in idle | done | '') new=working ;; esac
    ;;
  substop)
    new=$cur
    [ "$sub" -gt 0 ] && sub=$((sub - 1))
    [ "$sub" = 0 ] && [ "$held" = 1 ] && { new=done held=; }
    ;;
  perm)   new=waiting ;;
  # Claude's "waiting for input" notice (idle_prompt) is not a question:
  # the turn is over, so a session still marked working (a turn started by a
  # background task's notice, which has no Stop) is done. While background
  # agents run it stays working. Any other notice asks something.
  notify)
    [ "$cur" = working ] && [ "$held" != 1 ] || exit 0
    IFS= read -r line
    case "$line" in *'"idle_prompt"'*) new=done ;; *) new=waiting ;; esac
    ;;
  tool)   [ "$cur" = waiting ] || exit 0; new=working ;;
  # Antigravity's image generator (agy runs this only for generate_image):
  # a quota error notes "out" and the wait it names ("3h58m48s"); the next
  # image made clears it. The file's time is the error's time.
  image)
    q="__STATE_DIR__/_imgquota"
    IFS= read -r line
    e=${line#*'"error":"'}
    [ "$e" = "$line" ] && e=${line#*'"error": "'}
    [ "$e" = "$line" ] && exit 0
    e=${e%%'","'*}
    e=${e%%'", "'*}
    e=${e%%'"}'*}
    case "$e" in
      '')
        st=
        [ -r "$q" ] && read -r st < "$q"
        [ "$st" = out ] && printf 'ok\n' > "$q" 2>/dev/null
        ;;
      *[Qq]uota* | *RESOURCE_EXHAUSTED* | *'exhausted your capacity'*)
        r=${e#*'reset after '}
        [ "$r" = "$e" ] && r=
        r=${r%%[!0-9hms]*}
        printf 'out\n%s\n' "$r" > "$q" 2>/dev/null
        ;;
    esac
    exit 0
    ;;
  # A file changed: tell the panel (its code column follows the agent).
  edit)   printf '%s\n' "$ARGUS_ID" >> "__STATE_DIR__/_edit" 2>/dev/null; exit 0 ;; # appended: edits close together are all seen
  stop)
    if [ "$sub" -gt 0 ]; then new=working held=1; else new=done held=; fi
    ;;
  end)    new=ended sub=0 held= ;;
  *)      exit 0 ;;
esac
[ "$1" != start ] && [ "$new" = "$cur" ] && [ "$sub" = "$sub0" ] && [ "$held" = "$held0" ] && exit 0
printf '%s\n%s\n%s\n%s\n' "$new" "$sid" "$sub" "$held" > "$f" 2>/dev/null
exit 0
