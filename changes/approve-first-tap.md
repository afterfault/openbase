### Safe actions

- The first Approve on a held request no longer fails when it is pressed before
  the page details have arrived: the live panel enables the button once they
  are in, and `openbase actions approve` waits for them. Records say so with
  `describing`.
