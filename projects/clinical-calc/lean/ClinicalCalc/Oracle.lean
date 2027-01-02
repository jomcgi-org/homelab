import ClinicalCalc.LocalAnaesthetic
import Lean.Data.Json

open Lean ClinicalCalc ClinicalCalc.Rational ClinicalCalc.LocalAnaesthetic

-- Rust keeps the spelling of JSON numbers. Validate JSON before quoting
-- number tokens so that decimals such as 7e1 still reach the field validator.
open Std.Internal.Parsec Std.Internal.Parsec.String in
private def preserveNumbers : Parser String := do
  let parts ← many do
    let c ← any
    if c == '"' then return (Json.str (← Json.Parser.str)).compress
    if c.isDigit || c == '-' then
      let rest ← manyChars (satisfy fun x => x.isDigit || ".eE+-".contains x)
      return (Json.str (String.singleton c ++ rest)).compress
    return String.singleton c
  eof
  return String.join parts.toList

private def parseRequest (line : String) : Except String Json := do
  discard (Json.parse line)
  Json.parse (← preserveNumbers.run line)

private def decimal (j : Json) (key code : String) : Except String Rat := do
  let .ok (.str raw) := j.getObjVal? key | throw code
  let (whole, frac) ← match raw.trimAscii.toString.splitOn "." with
    | [w] => pure (w, "")
    | [w, f] => if f.isEmpty then throw code else pure (w, f)
    | _ => throw code
  unless !whole.isEmpty && (whole ++ frac).toList.all Char.isDigit do throw code
  let w := (whole.dropWhile (· == '0')).toString
  let f := (frac.dropEndWhile (· == '0')).toString
  unless w.length ≤ 9 && f.length ≤ 6 do throw code
  let some k := ("0" ++ w ++ f).toNat? | throw code
  return micro (k * 10^(6 - f.length))

private def checkKeys (j : Json) (keys : List String) : Except String Unit := do
  let .ok obj := j.getObj? | throw "invalid_input"
  for (key, _) in obj.toList do
    unless keys.contains key do throw "invalid_input"

-- Read all fields before checking ranges, as the Rust JSON interface does.
private def readDose (j : Json) : Except String (Drug × Rat × Rat) := do
  checkKeys j ["drug", "concentration_percent", "volume_ml"]
  let .ok (.str id) := j.getObjVal? "drug" | throw "unknown_drug"
  let some s := formulary.find? (·.drug.id == id) | throw "unknown_drug"
  let c ← decimal j "concentration_percent" "invalid_concentration"
  return (s.drug, c, ← decimal j "volume_ml" "invalid_volume")

private def validateDose (raw : Drug × Rat × Rat) : Except String Dose := do
  let (drug, c, ml) := raw
  let some s := formulary.find? (fun s => s.drug == drug && s.percent == c)
    | throw "invalid_concentration"
  unless 0 < ml do throw "invalid_volume"
  return ⟨s, ml⟩

private def exactDecimal (q : Rat) : Json := Id.run do
  for places in [:39] do
    let scale := 10 ^ places
    if scale % q.den == 0 then
      return .str (toString (JsonNumber.mk (q.num * (scale / q.den : Nat)) places))
  return .str (toFractionString q)

private def doseJson (w : Rat) (x : Dose) : Json :=
  let share := doseFraction w x
  Json.mkObj [
    ("drug", .str x.strength.drug.id),
    ("concentration_percent", exactDecimal x.strength.percent),
    ("volume_ml", exactDecimal x.ml),
    ("dose_mg", exactDecimal (doseMg x)),
    ("percent_of_max", .str (ceilHundredthsString (share * 100))),
    ("fraction_of_max_exact", .str (toFractionString share))]

private def volumeJson (v : Strength × Rat × Rat) : Json :=
  let (s, m, r) := v
  Json.mkObj [
    ("concentration_percent", exactDecimal s.percent),
    ("mg_per_ml", exactDecimal (mgPerMl s)),
    ("max_ml", .str (floorHundredthsString m)),
    ("max_ml_exact", .str (toFractionString m)),
    ("remaining_ml", .str (floorHundredthsString r)),
    ("remaining_ml_exact", .str (toFractionString r))]

private def drugJson (w : Rat) (result : Calculation) (d : Drug) : Json :=
  let m := maxMg w d
  let r := m * result.remaining
  let strengths := result.volumes.filter (·.1.drug == d)
  Json.mkObj [
    ("id", .str d.id),
    ("max_mg_per_kg", exactDecimal d.maxMgPerKg),
    ("max_mg", .str (floorHundredthsString m)),
    ("max_mg_exact", .str (toFractionString m)),
    ("remaining_mg", .str (floorHundredthsString r)),
    ("remaining_mg_exact", .str (toFractionString r)),
    ("concentrations", toJson (strengths.map volumeJson))]

private def evaluate (j : Json) : Except String Json := do
  let key := "local_anaesthetic_in_last_4_hours"
  checkKeys j ["weight_kg", "prior_doses", key]
  let w ← decimal j "weight_kg" "invalid_weight"
  let .arr ds := (j.getObjVal? "prior_doses").toOption.getD (.arr #[]) | throw "invalid_input"
  if let .ok answer := j.getObjVal? key then
    let .bool given := answer | throw "invalid_input"
    if given == ds.isEmpty then throw "inconsistent_history"
  let raw ← ds.toList.mapM readDose
  unless minWeightKg ≤ w ∧ w ≤ maxWeightKg do throw "invalid_weight"
  unless raw.length ≤ maxPriorDoses do throw "invalid_input"
  let doses ← raw.mapM validateDose
  let result ← calculate w doses
  let status := match result.status with
    | .belowLimit => "below_limit"
    | .atLimit => "at_limit"
    | .exceeded => "exceeded"
  let drugs := (formulary.map Strength.drug).eraseDups
  return Json.mkObj [
    ("weight_kg", exactDecimal w),
    ("prior_doses", toJson (doses.map (doseJson w))),
    ("used_fraction_exact", .str (toFractionString result.used)),
    ("remaining_fraction_exact", .str (toFractionString result.remaining)),
    ("percent_used", .str (ceilHundredthsString (result.used * 100))),
    ("percent_used_exact", .str (toFractionString (result.used * 100))),
    ("percent_remaining", .str (floorHundredthsString (result.remaining * 100))),
    ("limit_status", .str status),
    ("max_dose_reached", .bool result.reached),
    ("max_dose_exceeded", .bool result.exceeded),
    ("drugs", toJson (drugs.map (drugJson w result)))]

def main : IO Unit := do
  let input ← IO.getStdin
  repeat
    let line ← input.getLine
    if line.isEmpty then break
    match (parseRequest line).mapError (fun _ => "invalid_input") >>= evaluate with
    | .ok answer => IO.println answer.compress
    | .error code => IO.println (Json.mkObj [("error", .str code)]).compress
