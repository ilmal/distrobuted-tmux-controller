# bash completion for dtc (distributed tmux controller)
#
# `dtc <TAB>` completes the fleet's session names from the live registry, so
# `dtc gradr-<TAB>` lists every gradr session to pick from. Read from the hub
# (works when the local machine has no server) and cached for a few seconds so
# a TAB-spam burst runs `dtc ls` once, not once per keystroke.

_dtc_sessions() {
    local now cache ttl=5
    cache="${XDG_CACHE_HOME:-$HOME/.cache}/dtc/sessions"
    now=${EPOCHSECONDS:-$(date +%s)}
    if ! { [ -f "$cache" ] && [ $(( now - $(stat -c %Y "$cache" 2>/dev/null || echo 0) )) -lt $ttl ]; }; then
        mkdir -p "${cache%/*}" 2>/dev/null
        dtc ls 2>/dev/null \
            | sed 's/\x1b\[[0-9;]*m//g' \
            | awk 'NR>1 { d = $1; if (d == "○" || d == "●") print $2 }' \
            > "$cache" 2>/dev/null
    fi
    [ -f "$cache" ] && cat "$cache"
}

_dtc() {
    local cur prev sub
    cur=${COMP_WORDS[COMP_CWORD]}
    prev=${COMP_WORDS[COMP_CWORD-1]:-}

    # --host / --sort take fixed value sets
    case "$prev" in
        --host) COMPREPLY=( $(compgen -W "node1 main laptop" -- "$cur") ); return ;;
        --sort) COMPREPLY=( $(compgen -W "color host activity created name cluster" -- "$cur") ); return ;;
    esac

    if [ "$COMP_CWORD" -eq 1 ]; then
        sub="attach new n kill color ls clusters mirror agent hub init version"
        COMPREPLY=( $(compgen -W "$sub" -- "$cur") )
        COMPREPLY+=( $(compgen -W "$(_dtc_sessions)" -- "$cur") )
        return
    fi

    # subcommand argument position -> session names (and the palette after `color`)
    case "${COMP_WORDS[1]}" in
        attach|kill|mirror) COMPREPLY=( $(compgen -W "$(_dtc_sessions)" -- "$cur") ) ;;
        color)
            if [ "$COMP_CWORD" -eq 2 ]; then
                COMPREPLY=( $(compgen -W "$(_dtc_sessions)" -- "$cur") )
            else
                COMPREPLY=( $(compgen -W "red orange yellow green cyan blue purple pink gray none" -- "$cur") )
            fi ;;
        new|n) COMPREPLY=( $(compgen -W "$(_dtc_sessions)" -- "$cur") ) ;;
        *) COMPREPLY=( $(compgen -W "$(_dtc_sessions)" -- "$cur") ) ;;
    esac
}

complete -F _dtc dtc
