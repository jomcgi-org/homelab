import Lean

open Lean

/-- Inspect compiled declarations without elaborating commands from the package. -/
private def audit (modules : List Name) (symbols : List String) : MetaM Json := do
  let env ← getEnv
  for mod in modules do
    let some idx := env.getModuleIdx? mod | throwError "missing module {mod}"
    for decl in env.header.moduleData[idx.toNat]!.constants do
      if decl.type.hasSorry || (decl.value? (allowOpaque := true)).any Expr.hasSorry then
        return Json.mkObj [("error", .str s!"{decl.name} uses sorryAx")]
  let mut rows := #[]
  for symbol in symbols do
    let name := symbol.toName
    let some (.thmInfo thm) := env.find? name
      | return Json.mkObj [("error", .str s!"missing theorem {symbol}")]
    let some idx := env.getModuleIdxFor? name | throwError "no module for {name}"
    unless modules.contains env.header.moduleNames[idx.toNat]! do
      return Json.mkObj [("error", .str s!"{name} is outside the package")]
    let axioms ← collectAxioms name
    unless axioms.all (#[``propext, ``Classical.choice, ``Quot.sound].contains ·) do
      return Json.mkObj [("error", .str s!"{name} depends on forbidden axioms {axioms}")]
    let type := (← Meta.ppExpr thm.type).pretty 120
    rows := rows.push <| Json.mkObj [
      ("symbol", .str symbol), ("axioms", toJson (axioms.map toString)), ("lean_type", .str type)]
  return .arr rows

def main (args : List String) : IO Unit := do
  let modules := (args.takeWhile (· != "--")).map String.toName
  let symbols := args.drop (modules.length + 1)
  searchPathRef.modify (· ++ [System.FilePath.mk "."])
  -- Keep package extensions (including custom printers) out of the audit.
  let env ← importModules (modules.toArray.map fun m => { module := m }) {} (loadExts := false)
  let opts := pp.all.set {} true
  let (result, _, _) ← (audit modules symbols).toIO
    { fileName := "<audit>", fileMap := default, options := opts } { env }
  IO.println result.compress
