import type { components } from './generated/openapi'

export type CreateInvestigationRequest =
  components['schemas']['CreateInvestigationRequest']
export type InvestigationAccepted =
  components['schemas']['InvestigationAccepted']
export type InvestigationLimits = components['schemas']['InvestigationLimits']
export type InvestigationStatus = components['schemas']['InvestigationStatus']
export type InvestigationStatusSnapshot = Pick<
  InvestigationStatus,
  | 'id'
  | 'status'
  | 'stage'
  | 'progress'
  | 'partial_result'
  | 'pending_review_count'
  | 'pending_officer_record_id'
  | 'review_count'
  | 'subject_name'
  | 'root_entity_id'
  | 'member_entity_active'
  | 'updated_at'
> & {
  sources: Pick<
    InvestigationStatus['sources'][number],
    | 'source_code'
    | 'source_name'
    | 'record_count'
    | 'status'
    | 'active_job_count'
    | 'terminal_job_count'
    | 'known_job_count'
    | 'succeeded_job_count'
    | 'attempt_count'
    | 'next_attempt_at'
    | 'error_code'
    | 'error_detail'
    | 'updated_at'
  >[]
}
export type Problem = components['schemas']['Problem']
export type SourceCatalog = components['schemas']['SourceCatalog']
export type SubjectInput = components['schemas']['SubjectInput']
export type ReviewPage = components['schemas']['ReviewPage']
export type ReviewHistoryPage = components['schemas']['ReviewHistoryPage']
export type ReviewRelatedEvidencePage =
  components['schemas']['ReviewRelatedEvidencePage']
export type MatchReview = components['schemas']['MatchReview']
export type ReviewDecisionRequest =
  components['schemas']['ReviewDecisionRequest']
export type RevertReviewDecisionRequest =
  components['schemas']['RevertReviewDecisionRequest']
export type ReviewDecisionResult = components['schemas']['ReviewDecisionResult']
export type EntityDetails = components['schemas']['EntityDetails']
// The generator emits the anyOf support clauses as alternatives to the required fields.
type DerivedGraphEdge = Extract<
  components['schemas']['DerivedGraphEdge'],
  { key: string }
>
export type InvestigationGraph = Omit<
  components['schemas']['InvestigationGraph'],
  'derived_edges'
> & {
  derived_edges: DerivedGraphEdge[]
}
export type RelationshipDetails = components['schemas']['RelationshipDetails']
export type InvestigationTimeline =
  components['schemas']['InvestigationTimeline']
export type TimelineItem = components['schemas']['TimelineItem']
export type ClaimEvidence = components['schemas']['ClaimEvidence']
export type InvestigationSourceRecordPage =
  components['schemas']['InvestigationSourceRecordPage']
