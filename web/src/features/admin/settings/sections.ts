export const SECTIONS = ['provider', 'models', 'access', 'features', 'policy', 'limits'] as const
export type SectionId = (typeof SECTIONS)[number]

export const isSection = (value: string | null): value is SectionId => SECTIONS.some((section) => section === value)
