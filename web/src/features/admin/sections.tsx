import type { ComponentType } from 'react'
import type { Action, AssistantStatus, Me } from '../../api/types'
import { AssistantSection } from './AssistantSection'
import { AuditSection } from './AuditSection'
import { ChangeWindowsSection } from './ChangeWindowsSection'
import { AWSAccountsSection } from './AWSAccountsSection'
import { DigestsSection } from './DigestsSection'
import { GeneralSection } from './GeneralSection'
import { GitHubSection } from './GitHubSection'
import { GroupsSection } from './GroupsSection'
import { HealthPage } from '../health/HealthPage'
import { HelmSection } from './HelmSection'
import { SlackSection } from './SlackSection'
import { SnykSection } from './SnykSection'
import { SourcesSection } from './SourcesSection'
import { TerragruntSection } from './TerragruntSection'
import { SSOSection } from './SSOSection'
import { TerraDuckTelSection } from './TerraDuckTelSection'
import { TokensSection } from './TokensSection'
import { UsersSection } from './UsersSection'

export interface AdminSection {
  /** The last part of the address: /admin/<slug>. */
  slug: string
  label: string
  /** The permission needed to see the section; an administrator sees all. */
  action: Action
  component: ComponentType
  /** Further conditions on top of the action; a section without one is shown whenever the action allows it. */
  visible?: (me: Me, status: AssistantStatus | undefined) => boolean
}

/** In tab order. Each section component takes no props and makes requests only once it is shown. */
export const adminSections: readonly AdminSection[] = [
  { slug: 'general', label: 'General', action: 'manage_connections', component: GeneralSection },
  {
    slug: 'change-windows',
    label: 'Change windows',
    action: 'manage_connections',
    component: ChangeWindowsSection,
    visible: (me) => me.admin,
  },
  { slug: 'users', label: 'Users', action: 'manage_access', component: UsersSection },
  { slug: 'tokens', label: 'CLI tokens', action: 'manage_access', component: TokensSection },
  { slug: 'groups', label: 'Groups and permissions', action: 'manage_access', component: GroupsSection },
  { slug: 'sso', label: 'Single sign-on', action: 'manage_access', component: SSOSection },
  { slug: 'aws', label: 'AWS accounts', action: 'manage_connections', component: AWSAccountsSection },
  { slug: 'github', label: 'GitHub', action: 'manage_connections', component: GitHubSection },
  { slug: 'terraducktel', label: 'TerraDuckTel', action: 'manage_connections', component: TerraDuckTelSection },
  { slug: 'snyk', label: 'Snyk', action: 'manage_connections', component: SnykSection },
  { slug: 'sources', label: 'Git sources', action: 'manage_connections', component: SourcesSection },
  { slug: 'terragrunt', label: 'Terragrunt', action: 'manage_connections', component: TerragruntSection },
  { slug: 'helm', label: 'Helm', action: 'manage_connections', component: HelmSection },
  { slug: 'slack', label: 'Slack', action: 'manage_connections', component: SlackSection },
  { slug: 'digests', label: 'Weekly digests', action: 'manage_connections', component: DigestsSection },
  { slug: 'health', label: 'System health', action: 'manage_connections', component: HealthPage },
  { slug: 'audit', label: 'Audit log', action: 'view_audit', component: AuditSection },
  {
    slug: 'assistant',
    label: 'Assistant',
    action: 'manage_connections',
    component: AssistantSection,
    visible: (me, status) => me.admin && status?.available === true,
  },
]
