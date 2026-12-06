# One stowage-deploy cycle of the fictional product notes on a TrueNAS SCALE VM. docs/demo/record.sh
# replaces @OUT@ with the directory the GIF and the logs go to, @SLUG@ with the deployment's slug,
# @FROM@ with the installer repository in the site's mirror and @ADDRESS@ with the VM's address,
# and runs this tape in the operator's directory. The long waits (an apply, a backup) are hidden:
# the recording shows each command, its plan and its answer.
#
# tape.log gets one line per command run at the prompt, its exit status, a tab, then the command;
# check.txt and sets.txt, written by hidden commands, are what `check` printed after the upgrade and
# the backup sets the store held before the remove.
Output "@OUT@/demo.gif"
Set Shell bash
Set FontSize 14
Set Width 1500
Set Height 860
Set Padding 24
Set Theme "Catppuccin Mocha"
Set TypingSpeed 40ms

Hide
Type `export PS1='\[\e[1;32m\]$\[\e[0m\] '; set -o history; PROMPT_COMMAND='printf "%s\t%s\n" "$?" "$(fc -ln -1 2>/dev/null | sed "s/^[[:space:]]*//")" >>@OUT@/tape.log'; clear`
Enter
Sleep 2s
Show

# The product's release 1.0.0, from the mirror: its OpenTofu package and installer pinned.
Type "stowage-deploy release notes 1.0.0 --from @FROM@" Sleep 300ms Enter
Sleep 4s
Hide
Wait+Line@1200s /\$$/
Show
Sleep 4s

# The deployment: its plan shown, then confirmed.
Type "stowage-deploy create @SLUG@ -t demo --address @ADDRESS@" Sleep 300ms Enter
Sleep 3s
Hide
Wait+Screen@1800s /make it\?/
Show
Sleep 5s
Left Sleep 1s Enter
Sleep 4s
Hide
Wait+Line@5400s /\$$/
Show
Sleep 5s

Type "stowage-deploy check @SLUG@" Sleep 300ms Enter
Wait+Line@600s /\$$/
Sleep 5s

Type "stowage-deploy backup @SLUG@" Sleep 300ms Enter
Sleep 3s
Hide
Wait+Line@3600s /\$$/
Show
Sleep 4s

# The next release pinned, then the upgrade: a backup set first, its plan shown, confirmed.
Type "stowage-deploy release notes 1.0.1" Sleep 300ms Enter
Sleep 3s
Hide
Wait+Line@1200s /\$$/
Show
Sleep 4s

Type "stowage-deploy upgrade @SLUG@" Sleep 300ms Enter
Sleep 3s
Hide
Wait+Screen@3600s /1\.0\.1\?/
Show
Sleep 5s
Left Sleep 1s Enter
Sleep 4s
Hide
Wait+Line@5400s /\$$/
Show
Sleep 5s

Type "stowage-deploy show @SLUG@" Sleep 300ms Enter
Wait+Line@300s /\$$/
Sleep 4s

# The box itself says the release it runs.
Type "stowage-deploy check @SLUG@" Sleep 300ms Enter
Wait+Line@600s /\$$/
Sleep 6s

Hide
Type "stowage-deploy check @SLUG@ >@OUT@/check.txt 2>&1; ls .state/stowage-deploy/@SLUG@/backups/*/set.json >@OUT@/sets.txt 2>&1; clear" Enter
Wait+Line@300s /\$$/
Show

# The deployment removed, its slug typed back.
Type "stowage-deploy remove @SLUG@" Sleep 300ms Enter
Wait+Screen@300s /Type the slug/
Sleep 2s
Type "@SLUG@" Sleep 1s Enter
Sleep 4s
Hide
Wait+Line@3600s /\$$/
Show
Sleep 4s

Type "stowage-deploy list" Sleep 300ms Enter
Wait+Line@300s /\$$/
Sleep 5s
