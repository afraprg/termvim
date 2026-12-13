# Termvim shell integration for zsh: OSC 133 prompt and command marks, and
# OSC 7 for the working directory. Other terminals ignore these sequences.
[[ -n "$_TV_INTEGRATED" ]] && return
typeset -g _TV_INTEGRATED=1
typeset -gi _tv_running=0

_tv_precmd() {
  local ret=$?
  if (( _tv_running )); then
    builtin printf '\e]133;D;%s\a' "$ret"
    _tv_running=0
  fi
  builtin printf '\e]7;file://%s%s\a' "${HOST}" "${${PWD//\%/%25}// /%20}"
  builtin printf '\e]133;A\a'
  _tv_wrap_line_init
}

_tv_preexec() {
  # Keep our precmd first so it sees the command's exit status.
  if [[ "${precmd_functions[1]}" != _tv_precmd ]]; then
    precmd_functions=(_tv_precmd ${precmd_functions:#_tv_precmd})
  fi
  _tv_running=1
  # The command line, for Termvim's session list (one line, no control
  # characters, cut short). A line typed with a leading space is not
  # reported, like HIST_IGNORE_SPACE keeps it out of the history.
  local cmd=${1:-$2}
  if [[ -z "$cmd" || "$cmd" == [[:space:]]* ]]; then
    builtin printf '\e]133;C\a'
  else
    cmd=${cmd//[[:cntrl:]]/ }
    builtin printf '\e]133;C;cmd=%s\a' "${cmd[1,240]}"
  fi
}

# B: the line editor has the terminal and is reading input. Sent from
# zle-line-init, after the prompt is drawn, so Termvim never types ahead of
# it. Frameworks such as oh-my-zsh define zle-line-init directly, which
# replaces zsh's hook widgets, so at each prompt Termvim wraps whatever
# zle-line-init is current instead of registering a hook once.
typeset -g _tv_prev_line_init=

_tv_zle_line_init() {
  [[ -n "$_tv_prev_line_init" ]] && "$_tv_prev_line_init" "$@"
  builtin print -n '\e]133;B\a'
}

_tv_wrap_line_init() {
  [[ -o zle ]] || return
  zmodload -e zsh/zleparameter || zmodload zsh/zleparameter 2>/dev/null || return
  local cur=${widgets[zle-line-init]-}
  [[ "$cur" == user:_tv_zle_line_init ]] && return
  _tv_prev_line_init=
  [[ "$cur" == user:* ]] && _tv_prev_line_init=${cur#user:}
  zle -N zle-line-init _tv_zle_line_init
}

autoload -Uz add-zsh-hook
add-zsh-hook precmd _tv_precmd
add-zsh-hook preexec _tv_preexec

