@calculator:local_anaesthetic
Feature: Largest weight-based volume of one local anaesthetic
  Weight-based volumes with no previous dose in the last 4 hours.

  Scenario: The drugs, limits and strengths in the calculator
    The whole formulary.
    Given the patient weighs 70 kg
    When the calculator works out the volumes
    Then the calculator offers exactly these drugs:
      | drug                      | maximum dose | strengths                 |
      | Lidocaine                 | 3 mg/kg      | 1%, 2%                    |
      | Lidocaine with Adrenaline | 7 mg/kg      | 1%, 2%                    |
      | Levobupivacaine           | 2 mg/kg      | 0.1%, 0.125%, 0.25%, 0.5% |
      | Ropivacaine               | 3 mg/kg      | 0.2%                      |

  Scenario: A 70 kg adult with no earlier dose
    Given the patient weighs 70 kg
    And no local anaesthetic was given in the last 4 hours
    When the calculator works out the volumes
    Then the largest weight-based volumes are:
      | drug                      | strength | volume    |
      | Lidocaine                 | 1%       | 21.00 ml  |
      | Lidocaine                 | 2%       | 10.50 ml  |
      | Lidocaine with Adrenaline | 1%       | 49.00 ml  |
      | Lidocaine with Adrenaline | 2%       | 24.50 ml  |
      | Levobupivacaine           | 0.1%     | 140.00 ml |
      | Levobupivacaine           | 0.125%   | 112.00 ml |
      | Levobupivacaine           | 0.25%    | 56.00 ml  |
      | Levobupivacaine           | 0.5%     | 28.00 ml  |
      | Ropivacaine               | 0.2%     | 105.00 ml |
    And every remaining volume equals the largest weight-based volume
    And 0.00% of the maximum dose has been used
    And the maximum dose has not been reached

  Scenario: A 20 kg child with no earlier dose
    Given the patient weighs 20 kg
    And no local anaesthetic was given in the last 4 hours
    When the calculator works out the volumes
    Then the largest weight-based volumes are:
      | drug                      | strength | volume   |
      | Lidocaine                 | 1%       | 6.00 ml  |
      | Lidocaine                 | 2%       | 3.00 ml  |
      | Lidocaine with Adrenaline | 1%       | 14.00 ml |
      | Lidocaine with Adrenaline | 2%       | 7.00 ml  |
      | Levobupivacaine           | 0.1%     | 40.00 ml |
      | Levobupivacaine           | 0.125%   | 32.00 ml |
      | Levobupivacaine           | 0.25%    | 16.00 ml |
      | Levobupivacaine           | 0.5%     | 8.00 ml  |
      | Ropivacaine               | 0.2%     | 30.00 ml |
    And every remaining volume equals the largest weight-based volume

  @boundary
  Scenario: The lightest patient, a 5 kg infant
    Given the patient weighs 5 kg
    And no local anaesthetic was given in the last 4 hours
    When the calculator works out the volumes
    Then the largest weight-based volumes are:
      | drug                      | strength | volume   |
      | Lidocaine                 | 1%       | 1.50 ml  |
      | Lidocaine                 | 2%       | 0.75 ml  |
      | Lidocaine with Adrenaline | 1%       | 3.50 ml  |
      | Lidocaine with Adrenaline | 2%       | 1.75 ml  |
      | Levobupivacaine           | 0.1%     | 10.00 ml |
      | Levobupivacaine           | 0.125%   | 8.00 ml  |
      | Levobupivacaine           | 0.25%    | 4.00 ml  |
      | Levobupivacaine           | 0.5%     | 2.00 ml  |
      | Ropivacaine               | 0.2%     | 7.50 ml  |

  @boundary
  Scenario: The heaviest patient, a 120 kg adult
    Given the patient weighs 120 kg
    And no local anaesthetic was given in the last 4 hours
    When the calculator works out the volumes
    Then the largest weight-based volumes are:
      | drug                      | strength | volume    |
      | Lidocaine                 | 1%       | 36.00 ml  |
      | Lidocaine                 | 2%       | 18.00 ml  |
      | Lidocaine with Adrenaline | 1%       | 84.00 ml  |
      | Lidocaine with Adrenaline | 2%       | 42.00 ml  |
      | Levobupivacaine           | 0.1%     | 240.00 ml |
      | Levobupivacaine           | 0.125%   | 192.00 ml |
      | Levobupivacaine           | 0.25%    | 96.00 ml  |
      | Levobupivacaine           | 0.5%     | 48.00 ml  |
      | Ropivacaine               | 0.2%     | 180.00 ml |

  Scenario Outline: A weight with decimals, <weight> kg
    Volumes round down to two decimal places.
    Given the patient weighs <weight> kg
    And no local anaesthetic was given in the last 4 hours
    When the calculator works out the volumes
    Then the largest weight-based volume of <strength> <drug> is <volume> ml

    Examples:
      | weight | strength | drug                      | volume |
      | 12.7   | 2%       | Lidocaine                 | 1.90   |
      | 12.7   | 2%       | Lidocaine with Adrenaline | 4.44   |
      | 12.7   | 0.2%     | Ropivacaine               | 19.05  |
      | 70.55  | 1%       | Lidocaine                 | 21.16  |
      | 70.55  | 0.125%   | Levobupivacaine           | 112.88 |
      | 70.55  | 0.2%     | Ropivacaine               | 105.82 |
