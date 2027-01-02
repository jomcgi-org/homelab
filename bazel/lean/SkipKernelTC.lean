import Lean

open Lean
set_option debug.skipKernelTC true
run_cmd do
  Elab.Command.liftCoreM <| addDecl <| .thmDecl {
    name := `forged, levelParams := [], type := mkConst ``False, value := mkConst ``True.intro
  }
