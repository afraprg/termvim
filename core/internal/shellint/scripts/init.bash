# Termvim shell integration for bash (installed by termvimd), loaded with
# --init-file. It first loads the user's startup files the way bash would.
if [[ "$TERMVIM_BASH_LOGIN" == 1 ]]; then
  unset TERMVIM_BASH_LOGIN
  [[ -r /etc/profile ]] && . /etc/profile
  for _tv_f in "$HOME/.bash_profile" "$HOME/.bash_login" "$HOME/.profile"; do
    if [[ -r "$_tv_f" ]]; then
      . "$_tv_f"
      break
    fi
  done
  unset _tv_f
else
  [[ -r "$HOME/.bashrc" ]] && . "$HOME/.bashrc"
fi

if [[ -z "$_TV_INTEGRATED" ]]; then
  _TV_INTEGRATED=1
  _tv_running=0
  _tv_ready=0
  _tv_last=0

  _tv_status() { _tv_last=$?; }

  _tv_prompt() {
    if [[ $_tv_running == 1 ]]; then
      builtin printf '\e]133;D;%s\a' "$_tv_last"
      _tv_running=0
    fi
    local p="${PWD//%/%25}"
    builtin printf '\e]7;file://%s%s\a' "$HOSTNAME" "${p// /%20}"
    builtin printf '\e]133;A\a'
    # B at the end of the prompt: readline prints it after taking the
    # terminal, so input written then is not echoed ahead of the prompt.
    [[ "$PS1" == *'133;B'* ]] || PS1="$PS1"'\[\e]133;B\a\]'
    _tv_ready=1
  }

  _tv_preexec() {
    [[ $_tv_ready == 1 ]] || return
    [[ -n "$COMP_LINE" ]] && return
    case "$BASH_COMMAND" in _tv_status* | _tv_prompt*) return ;; esac
    _tv_ready=0
    _tv_running=1
    # The command, for Termvim's session list (the first simple command of
    # the line; one line, no control characters, cut short).
    local c="${BASH_COMMAND//[[:cntrl:]]/ }"
    builtin printf '\e]133;C;cmd=%s\a' "${c:0:240}"
  }

  PROMPT_COMMAND="_tv_status${PROMPT_COMMAND:+;$PROMPT_COMMAND};_tv_prompt"
  if (( BASH_VERSINFO[0] > 4 || (BASH_VERSINFO[0] == 4 && BASH_VERSINFO[1] >= 4) )); then
    # PS0 is shown after a command line is read, before it runs. The array
    # subscript sets the flags in this shell (prompt expansion is not a
    # subshell).
    _tv_noop=()
    PS0='${_tv_noop[_tv_running=1,_tv_ready=0]}\e]133;C\a'"$PS0"
  else
    trap '_tv_preexec' DEBUG
  fi
fi
