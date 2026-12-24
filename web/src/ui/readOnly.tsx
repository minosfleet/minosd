// What an editor says of a configuration it cannot edit: one an earlier
// release saved in a form this one only shows.

import { Link } from "react-router";

import { Alert } from "./parts";

/** A configuration of an old form has no editor: its page shows the text, and converts or deletes it. */
export function ReadOnly({ to }: { to: string }) {
  return (
    <Alert
      tone="info"
      title="This configuration is read-only"
      action={
        <Link className="btn" to={to}>
          Open the configuration
        </Link>
      }
    >
      <p>It uses a format this version of minosd no longer applies. Convert it on its page to edit it.</p>
    </Alert>
  );
}
