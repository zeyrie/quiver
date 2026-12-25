import { describe, expect, it } from 'vitest'

import { filesFromFolder, slugFromName } from './upload'

function fakeFile(path: string, content: string): File {
  const file = new File([content], path.split('/').pop() ?? path, { type: 'text/plain' })
  Object.defineProperty(file, 'webkitRelativePath', { value: path })
  return file
}

describe('filesFromFolder', () => {
  it('strips the chosen folder name from webkitRelativePath and reports the folder name', async () => {
    const { folderName, files } = await filesFromFolder([
      fakeFile('my-skill/SKILL.md', 'skill'),
      fakeFile('my-skill/scripts/run.sh', 'run'),
    ])
    expect(folderName).toBe('my-skill')
    expect(files.map((f) => f.path)).toEqual(['SKILL.md', 'scripts/run.sh'])
    expect(files.every((f) => f.include)).toBe(true)
    expect(new TextDecoder().decode(files[0].bytes)).toBe('skill')
  })

  it('leaves .DS_Store and __MACOSX/ unchecked instead of dropping them', async () => {
    const { files } = await filesFromFolder([
      fakeFile('my-skill/SKILL.md', 'skill'),
      fakeFile('my-skill/.DS_Store', 'junk'),
      fakeFile('my-skill/__MACOSX/._SKILL.md', 'junk'),
      fakeFile('my-skill/sub/.DS_Store', 'junk'),
    ])
    const included = Object.fromEntries(files.map((f) => [f.path, f.include]))
    expect(included).toEqual({
      '.DS_Store': false,
      'SKILL.md': true,
      '__MACOSX/._SKILL.md': false,
      'sub/.DS_Store': false,
    })
  })
})

describe('slugFromName', () => {
  it('strips .tar.gz and .tgz and makes a slug', () => {
    expect(slugFromName('My Skill.tar.gz')).toBe('my-skill')
    expect(slugFromName('My_Skill.tgz')).toBe('my-skill')
    expect(slugFromName('PDF helper')).toBe('pdf-helper')
    expect(slugFromName('--Weird--Name--')).toBe('weird-name')
    expect(slugFromName('a'.repeat(80)).length).toBe(64)
  })
})
