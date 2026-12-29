@calculator:local_anaesthetic @safety
Feature: Limits and refusals
  The calculator gives a complete answer or a clear refusal. It never guesses
  what the clinician meant. At the maximum dose, it shows zero for every drug.

  Scenario Outline: A weight outside 5 to 120 kg is refused (<weight> kg)
    Given the patient weighs <weight> kg
    And no local anaesthetic was given in the last 4 hours
    When the calculator works out the volumes
    Then the calculator refuses and says "Please enter a weight between 5 and 120 kg"

    Examples:
      | weight |
      | 4.99   |
      | 0      |
      | -70    |
      | 120.01 |
      | 700    |

  Scenario Outline: The limits themselves are accepted (<weight> kg)
    Given the patient weighs <weight> kg
    And no local anaesthetic was given in the last 4 hours
    When the calculator works out the volumes
    Then the largest weight-based volume of 1% Lidocaine is <volume> ml

    Examples:
      | weight | volume |
      | 5      | 1.50   |
      | 5.0    | 1.50   |
      | 120    | 36.00  |
      | 120.0  | 36.00  |

  Scenario Outline: A dose volume must be more than zero (<volume> ml)
    Given the patient weighs 70 kg
    And <volume> ml of 1% Lidocaine was given in the last 4 hours
    When the calculator works out the volumes
    Then the calculator refuses and says "Dose 1: please enter a volume greater than 0 ml."

    Examples:
      | volume |
      | 0      |
      | 0.00   |
      | -5     |

  Scenario: The refusal names the dose that is wrong
    Given the patient weighs 70 kg
    And 5 ml of 1% Lidocaine was given in the last 4 hours
    And 0 ml of 0.25% Levobupivacaine was given in the last 4 hours
    When the calculator works out the volumes
    Then the calculator refuses and says "Dose 2: please enter a volume greater than 0 ml."

  Scenario: A strength that the drug does not have is refused
    Given the patient weighs 70 kg
    And 10 ml of 0.75% Ropivacaine was given in the last 4 hours
    When the calculator works out the volumes
    Then the calculator refuses and says "Dose 1: Ropivacaine is available here only as 0.2%."

  Scenario: A drug that is not in the calculator is refused
    Given the patient weighs 70 kg
    And 10 ml of 0.25% Bupivacaine was given in the last 4 hours
    When the calculator works out the volumes
    Then the calculator refuses and says "Dose 1: Bupivacaine is not a drug in this calculator."

  Scenario: Earlier doses without details are refused
    The clinician says that the patient had local anaesthetic, but records no
    dose. The full maximum would be wrong, so the calculator waits.
    Given the patient weighs 70 kg
    And local anaesthetic was given in the last 4 hours, but no dose is recorded
    When the calculator works out the volumes
    Then the calculator refuses and says "Please enter each local anaesthetic dose given in the last 4 hours"

  Scenario: The answer "No" with a recorded dose is refused
    The answer and the list of doses disagree. The calculator does not choose
    one of them.
    Given the patient weighs 70 kg
    And no local anaesthetic was given in the last 4 hours
    And 10 ml of 1% Lidocaine was given in the last 4 hours
    When the calculator works out the volumes
    Then the calculator refuses and says "The answer is no local anaesthetic in the last 4 hours, but doses are recorded"

  @boundary
  Scenario: One hundredth of a millilitre below the maximum
    Given the patient weighs 70 kg
    And 20.99 ml of 1% Lidocaine was given in the last 4 hours
    When the calculator works out the volumes
    Then the maximum dose has not been reached
    And 99.96% of the maximum dose has been used
    And the remaining weight-based volume of 1% Lidocaine is 0.01 ml
    And the remaining weight-based volume of 2% Lidocaine is 0.00 ml

  @boundary
  Scenario: One thousandth of a millilitre below the maximum
    The used percentage is rounded up, so the screen shows 100.00%. The exact
    share is below 1, so the maximum is not reached. Each volume that is left is
    less than 0.01 ml and shows as 0.00 ml.
    Given the patient weighs 70 kg
    And 20.999 ml of 1% Lidocaine was given in the last 4 hours
    When the calculator works out the volumes
    Then the maximum dose has not been reached
    And 100.00% of the maximum dose has been used
    And exactly 20999/21000 of the maximum dose has been used
    And every drug at every strength shows 0.00 ml remaining

  @boundary
  Scenario: Exactly the maximum
    Given the patient weighs 70 kg
    And 21 ml of 1% Lidocaine was given in the last 4 hours
    When the calculator works out the volumes
    Then the maximum dose has been reached exactly
    And 100.00% of the maximum dose has been used
    And every drug at every strength shows 0.00 ml remaining

  @boundary
  Scenario: One hundredth of a millilitre above the maximum
    Given the patient weighs 70 kg
    And 21.01 ml of 1% Lidocaine was given in the last 4 hours
    When the calculator works out the volumes
    Then the maximum dose has been exceeded
    And 100.05% of the maximum dose has been used
    And every drug at every strength shows 0.00 ml remaining

  Scenario: A volume that never ends is cut and not rounded up
    One third of the maximum is used. The exact remaining volume of 1% Lidocaine
    with Adrenaline is 98/3 ml, which is 32.6666... ml. Normal rounding would
    show 32.67 ml, and that is slightly more than the maximum. The percentage
    is rounded the other way, up from 33.3333...%, for the same reason.
    Given the patient weighs 70 kg
    And 7 ml of 1% Lidocaine was given in the last 4 hours
    When the calculator works out the volumes
    Then exactly 1/3 of the maximum dose has been used
    And 33.34% of the maximum dose has been used
    And the exact remaining volume of 1% Lidocaine with Adrenaline is 98/3 ml
    And the remaining weight-based volume of 1% Lidocaine with Adrenaline is 32.66 ml

  Scenario Outline: The whole remaining volume of <strength> <drug> stays within the maximum
    If a clinician gives the volume on the screen in full, the total stays at or
    below 100% of the weight-based maximum.
    Given the patient weighs 70.55 kg
    And 7 ml of 1% Lidocaine was given in the last 4 hours
    When the calculator works out the volumes
    And the whole remaining volume of <strength> <drug> is then given
    Then no more than 100% of the maximum dose has been used in total

    Examples:
      | strength | drug                      |
      | 1%       | Lidocaine                 |
      | 2%       | Lidocaine                 |
      | 1%       | Lidocaine with Adrenaline |
      | 2%       | Lidocaine with Adrenaline |
      | 0.1%     | Levobupivacaine           |
      | 0.125%   | Levobupivacaine           |
      | 0.25%    | Levobupivacaine           |
      | 0.5%     | Levobupivacaine           |
      | 0.2%     | Ropivacaine               |
