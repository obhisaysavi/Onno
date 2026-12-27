export interface PnPHubHandle {
  hubURL: string;
  shotPath: (name: string) => string;
  mintOpenURL: () => string;
  stop: () => Promise<void>;
}

export function startPnPHub(): Promise<PnPHubHandle>;
