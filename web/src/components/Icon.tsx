import {
  Network,
  Activity,
  ChevronDown,
  ArrowLeft,
  ArrowRight,
  ArrowUpRight,
  Box,
  Database,
  HardDrive,
  Plug,
  ChevronLast,
  Clock,
  Code,
  Copy,
  Crown,
  Eye,
  Flag,
  Film,
  Folder,
  Globe,
  LayoutGrid,
  AppWindow,
  Container,
  ChartNoAxesCombined,
  HeartPulse,
  Logs,
  Heart,
  Headphones,
  History,
  KeyRound,
  Layers,
  Lock,
  LogOut,
  Menu,
  Moon,
  PanelLeftClose,
  Play,
  Plus,
  Rocket,
  Search,
  Server,
  Settings2,
  Shield,
  ShieldCheck,
  Star,
  Sun,
  Terminal,
  Trash2,
  User,
  Users,
  Wrench,
  X,
  Zap,
  GitBranch,
  Workflow,
  Check,
  Download,
  RotateCcw,
  ArchiveRestore,
} from "lucide-react";

import { siGithub } from "simple-icons";

function GitHubMark({ className }: { className?: string }) {
  return (
    <svg
      className={className}
      viewBox="0 0 24 24"
      fill="currentColor"
      aria-hidden="true"
    >
      <path d={siGithub.path} />
    </svg>
  );
}

const icons = {
  github: GitHubMark,
  database: Database,
  "hard-drive": HardDrive,
  plug: Plug,
  pipeline: Workflow,
  share: Network,
  check: Check,
  activity: Activity,
  arrow: ArrowUpRight,
  back: ArrowLeft,
  next: ArrowRight,
  box: Box,
  chevron: ChevronDown,
  clock: Clock,
  code: Code,
  copy: Copy,
  crown: Crown,
  eye: Eye,
  flag: Flag,
  film: Film,
  folder: Folder,
  globe: Globe,
  grid: LayoutGrid,
  app: AppWindow,
  container: Container,
  traffic: ChartNoAxesCombined,
  uptime: HeartPulse,
  logs: Logs,
  heart: Heart,
  headphones: Headphones,
  history: History,
  download: Download,
  restore: RotateCcw,
  archive: ArchiveRestore,
  key: KeyRound,
  layers: Layers,
  lock: Lock,
  logout: LogOut,
  menu: Menu,
  moon: Moon,
  sidebar: PanelLeftClose,
  play: Play,
  plus: Plus,
  rocket: Rocket,
  search: Search,
  server: Server,
  settings: Settings2,
  shield: Shield,
  "shield-check": ShieldCheck,
  star: Star,
  sun: Sun,
  terminal: Terminal,
  trash: Trash2,
  user: User,
  users: Users,
  wrench: Wrench,
  close: X,
  bolt: Zap,
  branch: GitBranch,
  "git-branch": GitBranch,
  expand: ChevronLast,
};
export function Icon({ name }: { name: string }) {
  const Shape = icons[name as keyof typeof icons] || Box;
  return <Shape className="icon" strokeWidth={1.6} aria-hidden="true" />;
}
export function Brand() {
  return (
    <>
      <span className="mark">
        <Icon name="arrow" />
      </span>
      <span>Startship</span>
    </>
  );
}
