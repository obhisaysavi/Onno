export interface SiteServerHandle {
  siteURL: string;
  stop: () => Promise<void>;
}

export function startSiteServer(): Promise<SiteServerHandle>;
