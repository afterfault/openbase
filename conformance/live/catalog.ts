// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { navigation } from "./navigation";
import { phaseFour } from "./phase-four";
import { phaseOne } from "./phase-one";
import { phaseZero } from "./phase-zero";
import { resources } from "./resources";

export const cases = [
  ...phaseZero,
  ...phaseOne,
  ...phaseFour,
  ...navigation,
  ...resources,
];
