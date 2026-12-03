import { GitHubPanel } from "./GitHubPanel";

const providers = [{ id: "github", Card: GitHubPanel }];

export function ConnectionsPanel() {
  return (
    <div className="account-stack" aria-label="Connections">
      {providers.map(({ id, Card }) => (
        <Card key={id} />
      ))}
    </div>
  );
}
