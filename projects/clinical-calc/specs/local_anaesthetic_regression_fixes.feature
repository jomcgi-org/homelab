@calculator:local_anaesthetic @regression
Feature: Faults of the earlier calculators that must not return
  Two earlier versions had faults. The first is the live web page, made with
  AppGyver. The second is a draft with the name mesop-la-calc. Each scenario
  describes one fault and shows the correct answer.

  @live-site
  Scenario: Levobupivacaine never shows a negative volume
    The live page showed negative volumes for 0.25% and 0.5% Levobupivacaine
    when the maximum dose was passed. For this patient, the sum without a stop
    at zero gives -24.00 ml of 0.25% and -12.00 ml of 0.5%. Every drug at every
    strength must show zero.
    Given the patient weighs 70 kg
    And 30 ml of 1% Lidocaine was given in the last 4 hours
    When the calculator works out the volumes
    Then the maximum dose has been exceeded
    And 142.86% of the maximum dose has been used
    And the remaining weight-based volume of 0.25% Levobupivacaine is 0.00 ml
    And the remaining weight-based volume of 0.5% Levobupivacaine is 0.00 ml
    And every drug at every strength shows 0.00 ml remaining

  @live-site
  Scenario: Too much Levobupivacaine also shows zero for every drug
    Given the patient weighs 70 kg
    And 30 ml of 0.5% Levobupivacaine was given in the last 4 hours
    When the calculator works out the volumes
    Then the maximum dose has been exceeded
    And 107.15% of the maximum dose has been used
    And every drug at every strength shows 0.00 ml remaining

  @draft
  Scenario: Plain Lidocaine uses 3 mg/kg
    The draft used 4.5 mg/kg, which gives 31.50 ml for this patient. That is one
    and a half times the correct maximum.
    Given the patient weighs 70 kg
    And no local anaesthetic was given in the last 4 hours
    When the calculator works out the volumes
    Then the largest weight-based volume of 1% Lidocaine is 21.00 ml

  @draft
  Scenario Outline: The drugs that the draft did not have (<drug>)
    The draft had no Lidocaine with Adrenaline and no Levobupivacaine.
    Given the patient weighs 70 kg
    And no local anaesthetic was given in the last 4 hours
    When the calculator works out the volumes
    Then the largest weight-based volume of <strength> <drug> is <volume> ml

    Examples:
      | drug                      | strength | volume |
      | Lidocaine with Adrenaline | 1%       | 49.00  |
      | Levobupivacaine           | 0.25%    | 56.00  |

  @draft
  Scenario Outline: A weight box without a usable number (<entry>)
    The draft stopped with a program error for text, and it calculated with a
    negative weight.
    Given the weight box contains <entry>
    And no local anaesthetic was given in the last 4 hours
    When the calculator works out the volumes
    Then the calculator refuses and says "Please enter a weight between 5 and 120 kg"

    Examples:
      | entry     |
      | ""        |
      | "seventy" |
      | "70kg"    |
      | "NaN"     |
      | "-70"     |

  @draft
  Scenario Outline: A volume box without a usable number (<entry>)
    Given the patient weighs 70 kg
    And <entry> ml of 1% Lidocaine was given in the last 4 hours
    When the calculator works out the volumes
    Then the calculator refuses and says "Dose 1: please enter a volume greater than 0 ml."

    Examples:
      | entry |
      | ""    |
      | "ten" |
      | "-5"  |

  @draft
  Scenario: A large earlier dose never leaves a negative volume
    The draft multiplied by a negative share when the earlier doses were above
    the maximum.
    Given the patient weighs 20 kg
    And 10 ml of 1% Lidocaine was given in the last 4 hours
    And 10 ml of 0.5% Levobupivacaine was given in the last 4 hours
    When the calculator works out the volumes
    Then the maximum dose has been exceeded
    And every drug at every strength shows 0.00 ml remaining
