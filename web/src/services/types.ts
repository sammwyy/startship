export interface Scoped {
  permissions?: string[];
}
export interface ServiceField {
  key: string;
  label: string;
  type: "text" | "password" | "number";
  default: string;
  generate: boolean;
  required: boolean;
  help: string;
}
export interface ServiceEngine {
  id: string;
  icon: string;
  logo?: string;
  name: string;
  category: string;
  description: string;
  image: string;
  scheme?: string;
  versions: string[];
  port: number;
  data_path: string;
  fields: ServiceField[] | null;
}
export interface Service {
  id: string;
  node_id?: string;
  workspace_id: string;
  name: string;
  engine: string;
  definition?: ServiceEngine;
  version: string;
  config: Record<string, string>;
  external_port: number;
  volume_id: string;
  status: string;
  last_error: string;
  container: string;
  created: string;
  updated: string;
  created_by: string;
}
export interface Volume {
  id: string;
  workspace_id: string;
  name: string;
  project_id: string;
  mount_path: string;
  service_id: string;
  purpose?: "restore" | "restore-previous";
  size_bytes: number;
  size_updated: string;
  created: string;
  created_by: string;
}
export type BackupDestinationKind = "local" | "s3";
export interface LocalDestinationConfig {
  path: string;
}
export interface S3DestinationConfig {
  endpoint: string;
  region?: string;
  bucket: string;
  prefix?: string;
  path_style?: boolean;
  iam?: boolean;
}
export interface BackupDestination {
  id: string;
  workspace_id: string;
  name: string;
  kind: BackupDestinationKind;
  config: LocalDestinationConfig & Partial<S3DestinationConfig>;
  has_credentials: boolean;
  enabled: boolean;
  verified_at: string | null;
  last_error: string;
  created_at: string;
  off_host: boolean;
  backups: number;
}
export type BackupConsistency = "paused" | "stopped";
export interface BackupPolicy {
  id: string;
  target_id: string;
  destination_id: string;
  enabled: boolean;
  schedule: string;
  timezone: string;
  description: string;
  next_due: string | null;
  keep_count: number;
  keep_days: number;
  before_deploy: "off" | "advisory" | "required";
  consistency: BackupConsistency;
  verify_mode: "size" | "full";
}
export interface BackupTarget {
  id: string;
  workspace_id: string;
  environment_id?: string;
  kind: "managed_service";
  resource_id: string;
  adapter: string;
  name: string;
  engine: string;
  version: string;
  available: boolean;
  policy: BackupPolicy | null;
  last_success: string | null;
  last_state: string;
}
export interface BackupManifest {
  format: string;
  version: number;
  backup_id: string;
  workspace_id: string;
  created_at: string;
  completed_at: string;
  trigger: string;
  adapter: string;
  startship_version: string;
  consistency: BackupConsistency;
  target: {
    kind: string;
    resource_id: string;
    name: string;
    engine?: string;
    engine_version?: string;
    environment_id?: string;
    volume_name?: string;
  };
  encryption: { mode: string };
  archive: {
    object: string;
    format: string;
    compression: string;
    digest: string;
    size_bytes: number;
    uncompressed_bytes: number;
    entries: number;
  };
}
export type BackupRunState =
  | "queued"
  | "capturing"
  | "uploading"
  | "verifying"
  | "completed"
  | "failed"
  | "deleting";
export interface BackupRun {
  id: string;
  workspace_id: string;
  destination_id: string;
  destination_name: string;
  destination_kind: BackupDestinationKind | "";
  target_id: string;
  policy_id: string;
  target: BackupManifest["target"];
  adapter: string;
  consistency: BackupConsistency;
  verify_mode: string;
  trigger: "manual" | "schedule" | "deploy" | "import";
  state: BackupRunState;
  object_key: string;
  manifest: BackupManifest | null;
  digest: string;
  size_bytes: number;
  pinned: boolean;
  created_at: string;
  verified_at: string | null;
  finished_at: string | null;
  retry_at: string | null;
  attempt: number;
  error: string;
  error_code: string;
  actor: string;
  stale: boolean;
}
export interface Backups {
  destinations: BackupDestination[];
  targets: BackupTarget[];
  runs: BackupRun[];
  next: string;
}
export type RestoreState =
  | "queued"
  | "verifying"
  | "restoring"
  | "validating"
  | "switching"
  | "completed"
  | "failed"
  | "unknown";
export interface RestoreRun {
  id: string;
  workspace_id: string;
  backup_id: string;
  target_id: string;
  target: {
    service_id: string;
    service_name: string;
    engine: string;
    version: string;
    was_running: boolean;
  };
  scratch_volume_id: string;
  old_volume_id: string;
  state: RestoreState;
  attempt: number;
  actor: string;
  error: string;
  error_code: string;
  created_at: string;
  finished_at: string | null;
  confirmed_at: string | null;
  awaiting_confirmation: boolean;
}
export type EndpointKind = "project" | "app" | "service";
export interface Endpoint {
  kind: EndpointKind;
  id: string;
}
export interface Connection {
  id: string;
  workspace_id: string;
  from: Endpoint;
  to: Endpoint;
  alias: string;
  env: Record<string, string>;
  created: string;
  created_by: string;
}
export interface WorkspaceNetwork {
  id: string;
  workspace_id: string;
  name: string;
  members: Endpoint[];
  created: string;
  created_by: string;
}
export interface Pipeline {
  build: {
    engine?: "docker" | "nixpacks" | "buildpacks";
    image?: string;
    commands?: string[];
    dockerfile?: string;
  };
  test: {
    image?: string;
    commands?: string[];
    expect_exit_code: number;
    expect_output?: string;
  };
  deploy: {
    image?: string;
    artifact?: string;
    static?: boolean;
    command?: string;
    port?: number;
    health_path?: string;
    expect_status?: number;
    health_timeout?: number;
    health_disabled?: boolean;
  };
}
export interface PipelineTemplate {
  id: string;
  name: string;
  description: string;
  icon: string;
  category: string;
  pipeline: Pipeline;
}
export interface DetectedPipeline {
  root_dir: string;
  check_static_output?: boolean;
  build_type: string;
  port: number;
  template: string;
  pipeline: Pipeline;
}
export interface Workspace extends Scoped {
  id: string;
  name: string;
  avatar_url?: string;
  created?: string;
}
export interface Project extends Workspace {
  project_icon?:
    | { type: "symbol"; symbol: string; revision: string }
    | { type: "favicon"; source?: string; revision: string };
  previews?: boolean;
  preview_namespace?: string;
  sleep_after?: number;
  sleeping?: boolean;
  uptime_monitoring?: boolean;
  resources_updated?: string;
  workspace_id: string;
  git_url?: string;
  source_archive?: string;
  github?: {
    integration_id: string;
    repository_id: number;
    repository: string;
  };
  webhook_filters?: {
    branches?: string[];
    include_paths?: string[];
    exclude_paths?: string[];
    skip_markers?: string[];
  };
  branch?: string;
  has_git_token?: boolean;
  webhook_secret?: string;
  root_dir?: string;
  build_type?: string;
  pipeline?: Pipeline;
  port?: number;
  test_command?: string;
  auto_deploy?: boolean;
  env?: Record<string, string>;
  active_deployment?: string;
}
export interface ProjectGitHubPush {
  received_at: number;
  source: "github_app" | "webhook";
  delivery_id?: string;
  ref?: string;
  branch?: string;
  commit_sha?: string;
  outcome: "queued" | "skipped" | "deleted" | "failed";
  reason_code: string;
  summary: string;
  detail?: string;
  deployment_id?: string;
  deployments_count?: number;
}
export interface ProjectGitHubPendingDelivery {
  delivery_id: string;
  received_at: number;
  state: "queued" | "processing" | "failed";
  attempts: number;
}
export interface ProjectGitHubPushStatus {
  evidence: "recorded" | "pending_delivery" | "failed_delivery" | "none";
  delivery_channel: "github_app" | "webhook" | "archive" | "unconfigured";
  missing_reason?: string;
  missing_detail?: string;
  latest?: ProjectGitHubPush;
  pending_delivery?: ProjectGitHubPendingDelivery;
}
export interface ProjectSourceInfo {
  kind: "github" | "git" | "archive" | "";
  branch?: string;
  can_manage: boolean;
  github?: Project["github"];
  git_url?: string;
  archive?: string;
  unavailable?: string;
  webhook_url?: string;
  push_status: ProjectGitHubPushStatus;
}
export interface GitHubIntegration {
  id: string;
  workspace_id: string;
  installation_id: number;
  account_id: number;
  account_login: string;
  account_type: string;
  account_avatar_url?: string;
  account_url?: string;
  status: "active" | "suspended" | "revoked" | "permissions" | "disconnected";
  verified_at?: number;
  connected_at: number;
  connected_actor: string;
  repository_selection?: string;
  repositories: number;
  unavailable_repositories: number;
  projects: number;
  manage_url?: string;
  remediation?: string;
}
export interface GitHubIntegrations {
  integrations: GitHubIntegration[];
  can_manage: boolean;
  configured: boolean;
  app_slug?: string;
  avatar_integration_id?: string;
}
export interface GitHubRepository {
  integration_id: string;
  repository_id: number;
  full_name: string;
  default_branch: string;
  private: boolean;
  available: boolean;
  verified_at?: number;
}
export interface GitHubAppSettings {
  configured: boolean;
  app_id?: number;
  slug?: string;
  client_id?: string;
  has_client_secret: boolean;
  updated_at?: number;
  integrations: number;
  webhook_url: string;
  public_webhook?: boolean;
  callback_url: string;
  settings_url?: string;
  permissions: string[];
  events: string[];
}
export interface GitHubWebhookDelivery {
  id: number;
  delivered_at: string;
  event: string;
  action: string;
  status: string;
  status_code: number;
  duration: number;
  redelivery: boolean;
  succeeded: boolean;
}
export interface GitHubWebhookDiagnostics {
  expected_url: string;
  github_url: string;
  content_type: string;
  insecure_ssl: string;
  url_matches: boolean;
  config_matches: boolean;
  status: "mismatch" | "delivery_failed" | "no_deliveries" | "ok";
  summary: string;
  guidance: string;
  latest_delivery: GitHubWebhookDelivery | null;
}
export interface EnvironmentLimits {
  memory_mb?: number;
  cpus?: number;
  pids_limit?: number;
}
export interface OOMEvent {
  id: number;
  project_id: string;
  environment_id?: string;
  app_id: string;
  deployment_id?: string;
  container: string;
  exit_code: number;
  memory_limit_bytes: number;
  finished_at: string;
  detected_at: number;
}
export interface Container {
  environment_id?: string;
  pipeline?: Pipeline;
  id: string;
  name: string;
  project_id: string;
  root_dir?: string;
  build_type?: string;
  port: number;
  status?: string;
  active_deployment?: string;
  release_id?: string;
}
export interface Release {
  environment_id?: string;
  preview_id?: string;
  branch?: string;
  id: string;
  project_id: string;
  status: string;
  created: string;
  commit?: string;
  container_releases?: string[];
  redeploy_of?: string;
  redeployable?: boolean;
  log?: string;
}
export interface Preview {
  id: string;
  project_id: string;
  branch: string;
  status: string;
  active_deployment?: string;
  sleeping?: boolean;
  commit?: string;
  addresses?: string[];
}
export interface DomainRoute {
  environment_id?: string;
  id: string;
  host: string;
  path_prefix: string;
  strip_prefix: boolean;
  port?: number;
  container_id?: string;
  app_id?: string;
  url?: string;
  certificate_id?: string;
  force_https?: boolean;
}
export interface EnvironmentMaintenance {
  enabled: boolean;
  headline?: string;
  message?: string;
  retry_after_seconds?: number;
  eta?: string;
  bypass_cidrs?: string[];
  bypass_token?: string;
  bypass_token_configured?: boolean;
  pause_cron?: boolean;
  stop_containers?: boolean;
  updated_at?: number;
}
export interface MaintenanceResponse {
  environment_id: string;
  environment_name: string;
  version: number;
  maintenance: EnvironmentMaintenance;
  containers_stopped: number;
  runtime_error?: string;
}
export interface DeploymentEnvironment {
  id: string;
  kind: "persistent" | "preview";
  name: string;
  production: boolean;
  traffic_view: boolean;
  ref_kind: "default" | "branch" | "tag";
  source_ref?: string;
  auto_deploy: boolean;
  state: "enabled" | "disabled";
  version: number;
  limits: EnvironmentLimits;
  maintenance?: EnvironmentMaintenance;
}
export interface ProjectStrategy {
  kind: "standard" | "compose";
  version: number;
  config: {
    directory?: string;
    file?: string;
    profiles?: string[];
    ingress_service?: string;
    ingress_port?: number;
  };
}
export interface Certificate {
  id: string;
  workspace_id: string;
  domains: string[];
  source: "upload" | "acme";
  cert_pem?: string;
  issuer: string;
  not_before: string;
  not_after: string;
  status: "pending" | "issuing" | "active" | "failed" | "expired";
  last_error?: string;
  auto_renew: boolean;
}
export interface ACMESettings {
  email: string;
  directory_url: string;
}
export interface WorkspaceDomain {
  id: string;
  name: string;
  apex: boolean;
  subdomains: boolean;
  routes: number;
  verified?: boolean;
  verification_record?: string;
  verification_token?: string;
  verified_at?: string;
  policies?: Partial<Record<DomainCoverage, DomainPolicy>>;
}
export type DomainCoverage = "apex" | "descendants";
export type DomainPolicy = "all" | "selected" | "restricted";
export type DomainPattern = "zone" | "host" | "wildcard" | "namespace";
export interface DomainGrant {
  id: string;
  coverage: DomainCoverage;
  project_id: string;
  environment_id?: string;
  pattern_kind: DomainPattern;
  pattern: string;
}
export interface EligibleDomain {
  name: string;
  coverage: DomainCoverage;
  policy: DomainPolicy;
  grants?: DomainGrant[];
}
export interface SidebarPreferences {
  favorites: string[];
  hidden: string[];
}
export interface UserPreferences {
  sidebar: SidebarPreferences;
}
export interface User extends Scoped {
  id: string;
  username: string;
  display_name?: string;
  email?: string;
  session_id?: string;
  platform_admin?: boolean;
  must_change_password?: boolean;
  platform_roles?: string[];
}
export interface AccountSession {
  id: string;
  ip: string;
  user_agent: string;
  logged_at: string;
  last_activity_at: string;
  expires_at: string;
}
export interface AccessToken {
  id: string;
  name: string;
  prefix: string;
  all_workspaces: boolean;
  workspaces: string[];
  access: "operate" | "admin";
  api: boolean;
  mcp: boolean;
  created_at: string;
  expires_at?: string;
  last_used_at?: string;
  last_used_ip?: string;
  last_user_agent?: string;
}
export interface ActivityEntry {
  id: number;
  at: string;
  actor: string;
  actor_id: string;
  action: string;
  target: string;
  scope: string;
  scope_id: string;
  source?: string;
  session_id?: string;
  token_id?: string;
  token?: string;
  detail?: unknown;
}
export interface SystemVersion {
  version: string;
  commit: string;
  unavailable_engines?: Record<string, string>;
  compose?: { available: boolean; version?: string };
}
export interface NetworkInterface {
  name: string;
  addresses: string[];
  up: boolean;
  loopback: boolean;
}
export interface DashboardHTTPSStatus {
  configured: boolean;
  active: boolean;
  status: string;
  acme_email?: string;
  issuer?: string;
  not_after?: string;
  last_error?: string;
  router_enabled: boolean;
}
export interface DashboardSettings {
  dashboard_listen?: string[];
  dashboard_domain?: string;
  trusted_proxies?: string[];
  public_url?: string;
}
export interface DashboardConfig {
  dashboard_listen: string[];
  dashboard_domain?: string;
  trusted_proxies?: string[];
  public_url?: string;
  suggested_public_url?: string;
  github_webhook_sync?: {
    synced: boolean;
    webhook_url: string;
    error?: string;
  };
  https?: DashboardHTTPSStatus;
  config_path: string;
}
export interface GitSourcePolicy {
  allow_local: boolean;
  allow_private_network: boolean;
}
export interface DomainPlatformPolicy {
  require_dns_verification: boolean;
  restrict_project_domains: boolean;
  admin_bypass: boolean;
}
export interface PlatformPolicies {
  git_source: GitSourcePolicy;
  domains: DomainPlatformPolicy;
  security: { require_totp: boolean };
}
export interface RouterSettings {
  enabled: boolean;
  http_listen: string[];
  https_listen: string[];
}
export interface RouterConfig extends RouterSettings {
  config_path: string;
  overridden: "router_disabled"[];
}
export interface UpdateRequest {
  version: string;
  by?: string;
  requested?: string;
}
export interface UpdateInfo {
  current: string;
  commit: string;
  latest?: string;
  update_available: boolean;
  development: boolean;
  release_url?: string;
  notes?: string;
  checked_at?: string;
  check_error?: string;
  self_update: boolean;
  pending?: UpdateRequest;
  update?: {
    state: "running" | "succeeded" | "failed";
    version: string;
    error?: string;
    started?: string;
    finished?: string;
  };
}
export interface Role {
  id: string;
  name: string;
  color: string;
  icon: string;
  permissions: string[];
  builtin: boolean;
  fixed?: boolean;
  members: number;
}
export interface Permission {
  key: string;
  label: string;
  description: string;
  group: string;
  scope: string;
}
export interface Assignment {
  id: string;
  user_id: string;
  role_id: string;
  scope: string;
  scope_id: string;
  project_name?: string;
}
export interface Member {
  user_id: string;
  username: string;
  roles: Assignment[];
}
export interface Override {
  scope: string;
  scope_id: string;
  subject_type: string;
  subject_id: string;
  allow: string[];
  deny: string[];
}
export interface AuditEntry {
  id?: string;
  at: string;
  actor: string;
  action: string;
  target: string;
  scope: string;
}
export interface TrafficBucket {
  at: number;
  requests: number;
  errors: number;
  average_ms: number;
  cpu_percent: number | null;
  memory_bytes: number | null;
}
export interface Traffic {
  total: {
    requests: number;
    errors: number;
    client_errors: number;
    average_ms: number;
    max_ms: number;
  };
  containers: {
    name: string;
    cpu_percent: number;
    memory_bytes: number;
    limit_bytes: number;
    pids?: number;
    app_id?: string;
    environment_id?: string;
  }[];
  resource_status: string;
  sampled_at: string;
  interval_seconds: number;
  buckets: TrafficBucket[];
  recent: {
    at: string;
    method: string;
    route: string;
    status: number;
    duration_ms: number;
  }[];
}

export type MigrationPlatform = "openship" | "dokploy" | "coolify";

export interface MigrationDiscoveredDomain {
  host: string;
  https?: boolean;
  path_prefix?: string;
  strip_prefix?: boolean;
  port?: number;
}

export interface MigrationDiscoveredVolume {
  source_type: string;
  source_name: string;
  mount_path: string;
  read_only?: boolean;
}

export interface MigrationDiscoveredProject {
  id: string;
  platform: MigrationPlatform;
  source_org?: string;
  source_project?: string;
  environment?: string;
  name: string;
  description?: string;
  source_kind: string;
  git_url?: string;
  branch?: string;
  root_dir?: string;
  build_type?: string;
  dockerfile?: string;
  docker_image?: string;
  port?: number;
  env_keys?: string[];
  env_count: number;
  domains?: MigrationDiscoveredDomain[];
  volumes?: MigrationDiscoveredVolume[];
  log_count: number;
  linked_services?: string[];
  compatible: boolean;
  warnings?: string[];
}

export interface MigrationDiscoveredService {
  id: string;
  platform: MigrationPlatform;
  source_org?: string;
  source_project?: string;
  environment?: string;
  name: string;
  engine?: string;
  raw_engine?: string;
  image?: string;
  version?: string;
  external_port?: number;
  config_keys?: string[];
  volumes?: MigrationDiscoveredVolume[];
  compatible: boolean;
  warnings?: string[];
}

export interface MigrationDetectedPlatform {
  platform: MigrationPlatform;
  name: string;
  detected: boolean;
  status: string;
  data_dir?: string;
  db_container?: string;
  error?: string;
  warnings?: string[];
  projects: MigrationDiscoveredProject[];
  services: MigrationDiscoveredService[];
}

export interface MigrationProjectSelection {
  source_id: string;
  target_workspace_id?: string;
  target_name?: string;
}

export interface MigrationServiceSelection {
  source_id: string;
  target_workspace_id?: string;
  target_name?: string;
}

export interface MigrationImportRequest {
  platform: MigrationPlatform;
  mode: "all" | "cherry_pick";
  target_workspace_id?: string;
  create_workspace_name?: string;
  copy_volumes?: boolean;
  import_domains?: boolean;
  import_env?: boolean;
  import_logs?: boolean;
  start_services?: boolean;
  deploy_projects?: boolean;
  projects?: MigrationProjectSelection[];
  services?: MigrationServiceSelection[];
}

export interface MigrationProjectResult {
  source_id: string;
  source_name: string;
  project_id?: string;
  project_name?: string;
  workspace_id?: string;
  volumes_copied: number;
  domains_imported: number;
  env_count: number;
  logs_imported: number;
  deployment_id?: string;
  status: string;
  warnings?: string[];
  error?: string;
}

export interface MigrationServiceResult {
  source_id: string;
  source_name: string;
  service_id?: string;
  service_name?: string;
  workspace_id?: string;
  engine?: string;
  volumes_copied: number;
  attached_projects: number;
  status: string;
  warnings?: string[];
  error?: string;
}

export interface MigrationJob {
  id: string;
  platform: MigrationPlatform;
  mode: string;
  status: string;
  target_workspace_id?: string;
  target_workspace_name?: string;
  created_by?: string;
  started_at: string;
  finished_at?: string;
  projects: MigrationProjectResult[];
  services: MigrationServiceResult[];
  logs: string[];
  warnings?: string[];
  error?: string;
}

export interface CronRun {
  id: string;
  job_id: string;
  project_id: string;
  trigger: "schedule" | "manual";
  status: "running" | "succeeded" | "failed" | "timed_out";
  exit_code?: number | null;
  started_at: string;
  finished_at?: string | null;
  duration_ms: number;
  image?: string;
  command?: string;
  error?: string;
  log?: string;
}

export interface CronJob {
  id: string;
  project_id: string;
  name: string;
  schedule: string;
  schedule_description?: string;
  command: string;
  container_id?: string;
  timezone: string;
  timeout_seconds: number;
  enabled: boolean;
  created_at: string;
  updated_at: string;
  next_run_at?: string | null;
  next_run_human?: string;
  running: boolean;
  last_run?: CronRun | null;
}

export interface CronContainerOption {
  id: string;
  name: string;
  image: string;
}

export interface CronSnapshot {
  jobs: CronJob[];
  runs: CronRun[];
  containers: CronContainerOption[];
  active_image?: string;
  has_active_image: boolean;
  can_manage: boolean;
  can_run: boolean;
  paused_by_maintenance?: boolean;
}
export interface CapturedRequestSummary {
  id: string;
  seq: number;
  at: string;
  project_id: string;
  environment_id: string;
  method: string;
  scheme: string;
  host: string;
  path: string;
  query?: string;
  status: number;
  duration_ms: number;
  request_size: number;
  response_size: number;
  client_ip?: string;
  replay_of?: string;
  upgrade?: boolean;
}
export interface CapturedHeader {
  name: string;
  value: string;
  redacted?: boolean;
}
export interface CapturedBody {
  encoding: "text" | "base64";
  data: string;
  size: number;
  truncated?: boolean;
  redacted?: boolean;
}
export interface CapturedRequest extends CapturedRequestSummary {
  proto: string;
  request_headers: CapturedHeader[];
  response_headers: CapturedHeader[];
  request_body?: CapturedBody;
  response_body?: CapturedBody;
  headers_trimmed?: boolean;
  curl: string;
  replay_blocker?: string;
}
export interface RequestsSnapshot {
  environment_id: string;
  enabled: boolean;
  capture_bodies: boolean;
  capacity: number;
  body_limit: number;
  can_manage: boolean;
  can_replay: boolean;
  requests: CapturedRequestSummary[];
}
export interface ReplayResult {
  status: number;
  duration_ms: number;
  headers: CapturedHeader[];
  body?: CapturedBody;
  request_id?: string;
}
