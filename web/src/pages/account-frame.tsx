import type {ReactNode} from 'react'
import {
  HStack,
  Layout,
  LayoutContent,
  LayoutHeader,
  StackItem,
  VStack,
} from '@astryxdesign/core/Layout'
import {Button} from '@astryxdesign/core/Button'
import {Heading, Text} from '@astryxdesign/core/Text'
import SectionTabs, {type Section} from './section-tabs'

export default function AccountFrame({
  section,
  onSection,
  title,
  subtitle,
  onLogout,
  children,
}: {
  section: Section
  onSection: (value: Section) => void
  title: string
  subtitle: string
  onLogout: () => void
  children: ReactNode
}) {
  return (
    <Layout
      height="fill"
      contentWidth={1000}
      defaultHasDividers
      header={
        <LayoutHeader hasDivider padding={4}>
          <VStack gap={3}>
            <HStack gap={4} vAlign="center">
              <StackItem size="fill">
                <VStack gap={1}>
                  <Heading level={1}>{title}</Heading>
                  <Text type="body" color="secondary">
                    {subtitle}
                  </Text>
                </VStack>
              </StackItem>
              <Button label="退出" onClick={onLogout} />
            </HStack>
            <SectionTabs value={section} onChange={onSection} />
          </VStack>
        </LayoutHeader>
      }
      content={<LayoutContent role="main">{children}</LayoutContent>}
    />
  )
}
