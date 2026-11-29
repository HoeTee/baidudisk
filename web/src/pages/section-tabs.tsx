import {Tab, TabList} from '@astryxdesign/core/TabList'

export type Section = 'files' | 'quota' | 'groups'

export default function SectionTabs({
  value,
  onChange,
}: {
  value: Section
  onChange: (value: Section) => void
}) {
  return (
    <TabList value={value} onChange={(next) => onChange(next as Section)} hasDivider>
      <Tab value="files" label="我的文件" />
      <Tab value="quota" label="成员配额" />
      <Tab value="groups" label="群组文件夹" />
    </TabList>
  )
}
