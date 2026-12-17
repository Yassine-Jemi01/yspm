package manager

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Yassine-Jemi01/yspm/internal/config"
	"github.com/Yassine-Jemi01/yspm/internal/model"
	"github.com/Yassine-Jemi01/yspm/internal/pathutil"
	"github.com/Yassine-Jemi01/yspm/internal/repo"
	"github.com/Yassine-Jemi01/yspm/internal/store"
)

type Manager struct {
	User       bool
	Paths      config.Paths
	repository string
	arch       string
	initErr    error
}

type dependencyRequest struct { Name, Op, Version, Arch string }
type resolvedPlan struct { Packages []model.Package; Requested []string }
type stagedPackage struct {
	Pkg        model.Package
	Archive    string
	Stage      string
	CleanupStage string
	Manifest   []model.FileEntry
	Scripts    map[string]string
	Legacy         bool
	HardcoreLegacy bool
	Command       string
	InstallDir string
}

func New(user bool, arch string) *Manager {
	p, err := config.NewPaths(user)
	if arch == "" {
		arch = config.HostArch()
	} else {
		arch = config.NormalizeArch(arch)
	}
	repository := config.RepositoryURL()
	if db, loadErr := store.LoadDBFor(user); loadErr == nil && db.Release != "" {
		repository = config.ReleaseRepositoryURL(db.Release)
	}
	return &Manager{User: user, Paths: p, repository: repository, arch: arch, initErr: err}
}

func (m *Manager) requirePrivileges(op string) error {
	if m.initErr != nil {
		return fmt.Errorf("initialize yspm paths: %w", m.initErr)
	}
	if m.User { return nil }
	if os.Geteuid() != 0 && m.Paths.Root == "/" {
		return fmt.Errorf("%s requires root privileges; rerun with sudo or use --user", op)
	}
	return nil
}

func (m *Manager) index() (model.Index, error) {
	if m.initErr != nil {
		return model.Index{}, fmt.Errorf("initialize yspm paths: %w", m.initErr)
	}
	if !config.IsHardcoreRepository() {
		if idx, err := repo.LoadCachedIndexFor(m.User); err == nil {
			if err := repo.ValidateStableIndex(idx); err == nil { return idx, nil }
		}
	}
	if err := m.Update(); err != nil { return model.Index{}, err }
	idx, err := repo.LoadCachedIndexFor(m.User)
	if err != nil { return model.Index{}, err }
	return idx, repo.ValidateStableIndex(idx)
}

func (m *Manager) Update() error {
	fmt.Printf("Updating stable repository...\n  %s\n", m.repository)
	var idx model.Index
	var rawIndex, signature []byte
	var err error
	if config.IsHardcoreRepository() {
		idx, err = repo.FetchHardcoreIndex(m.repository)
	} else {
		idx, rawIndex, signature, err = repo.FetchIndexData(m.repository)
	}
	if err != nil {
		return err
	}
	if err := repo.ValidateStableIndex(idx); err != nil {
		return err
	}
	if config.IsHardcoreRepository() {
		err = repo.CacheIndexFor(idx, m.User)
	} else {
		err = repo.CacheFetchedIndexFor(rawIndex, signature, m.User)
	}
	if err != nil {
		return fmt.Errorf("cache repository index: %w", err)
	}
	fmt.Printf("Release %s (%s) — %d packages — ABI %s.\n", idx.Release, idx.Channel, len(idx.Packages), valueOr(idx.ABI,"none"))
	return nil
}

func (m *Manager) Search(query string) ([]model.Package,error) {
	idx,err:=m.index();if err!=nil{return nil,err}
	query=strings.ToLower(query); seen:=map[string]model.Package{}
	for _,p:=range idx.Packages{
		if !m.packageUsable(p,m.arch,idx){continue}
		if strings.Contains(strings.ToLower(p.Name),query)||strings.Contains(strings.ToLower(p.Description),query){
			if old,ok:=seen[p.Name];!ok||compareVersion(p.Version,old.Version)>0{seen[p.Name]=p}
		}
	}
	out:=make([]model.Package,0,len(seen));for _,p:=range seen{out=append(out,p)}
	sort.Slice(out,func(i,j int)bool{return out[i].Name<out[j].Name});return out,nil
}

func (m *Manager) Info(name string)(model.Package,error){
	idx,err:=m.index();if err!=nil{return model.Package{},err}
	return m.findSatisfying(name,"",idx)
}

func (m *Manager) List(upgradable,explicit bool)([]model.InstalledPackage,error){
	db,err:=store.LoadDBFor(m.User);if err!=nil{return nil,err}
	var idx model.Index
	if upgradable{idx,err=m.index();if err!=nil{return nil,err}}
	out:=make([]model.InstalledPackage,0,len(db.Packages))
	for _,p:=range db.Packages{
		if explicit&&!p.Explicit{continue}
		if upgradable{
			candidate,e:=m.findSatisfying(p.Name,"",idx)
			if e!=nil||!packageNeedsUpgrade(candidate,p,idx){continue}
		}
		out=append(out,p)
	}
	sort.Slice(out,func(i,j int)bool{return out[i].Name<out[j].Name});return out,nil
}

func (m *Manager) Depends(name string) error {
	idx,err:=m.index();if err!=nil{return err}
	return m.printDependencyTree(name,idx,"",map[string]bool{})
}
func (m *Manager) printDependencyTree(name string,idx model.Index,prefix string,seen map[string]bool) error {
	p,err:=m.findSatisfying(name,"",idx);if err!=nil{return err}
	fmt.Printf("%s%s %s [%s]\n",prefix,p.Name,p.Version,valueOr(p.ABI,"no-abi"))
	if seen[p.Name]{return nil};seen[p.Name]=true
	for _,dep:=range p.Dependencies{
		r:=parseDependency(string(dep))
		child,e:=m.findSatisfying(r.Name,r.Op+r.Version,idx)
		if e!=nil{fmt.Printf("%s  ? %s (%s)\n",prefix,dep,e);continue}
		if err := m.printDependencyTree(child.Name, idx, prefix+"  ", seen); err != nil { return err }
	}
	return nil
}

func (m *Manager) Why(target string) error {
	db,err:=store.LoadDBFor(m.User);if err!=nil{return err}
	if p,ok:=db.Packages[target];ok&&p.Explicit{fmt.Printf("%s is explicitly installed.\n",target);return nil}
	for name,p:=range db.Packages{
		if name==target||!p.Explicit{continue}
		if chain,ok:=dependencyChain(name,target,db.Packages,map[string]bool{});ok{
			fmt.Printf("%s is required by %s via %s\n",target,name,strings.Join(chain," -> "));return nil
		}
	}
	fmt.Printf("No installed package requires %s.\n",target);return nil
}

func dependencyChain(start,target string,pkgs map[string]model.InstalledPackage,seen map[string]bool)([]string,bool){
	if seen[start]{return nil,false};seen[start]=true
	for _,d:=range pkgs[start].Dependencies{
		r:=parseDependency(string(d))
		if r.Name==target{return []string{start,target},true}
		if _,ok:=pkgs[r.Name];ok{if c,ok:=dependencyChain(r.Name,target,pkgs,seen);ok{return append([]string{start},c...),true}}
	}
	return nil,false
}

func (m *Manager) Explain(name string) error {
	p,err:=m.Info(name);if err!=nil{return err}
	fmt.Printf("Package: %s %s\nKind: %s\nABI: %s\nArchitecture: %s\n",p.Name,p.Version,p.Kind,valueOr(p.ABI,"none"),p.Architecture)
	printDeps("Dependencies",p.Dependencies);printDeps("Recommends",p.Recommends);printDeps("Suggests",p.Suggests)
	if len(p.Conflicts)>0{fmt.Printf("Conflicts: %s\n",strings.Join(p.Conflicts,", "))}
	if len(p.Provides)>0{fmt.Printf("Provides: %s\n",strings.Join(p.Provides,", "))}
	if len(p.SharedProvides)>0{fmt.Printf("Shared provides: %s\n",strings.Join(p.SharedProvides,", "))}
	if len(p.SharedRequires)>0{fmt.Printf("Shared requires: %s\n",strings.Join(p.SharedRequires,", "))}
	return nil
}

func printDeps(label string, ds []model.Dependency){if len(ds)==0{fmt.Printf("%s: none\n",label);return};out:=make([]string,len(ds));for i,d:=range ds{out[i]=string(d)};fmt.Printf("%s: %s\n",label,strings.Join(out,", "))}

func (m *Manager) InstallMany(names []string, yes, autoSnapshot bool) error {
	return m.runTransaction("install",names,yes,false,autoSnapshot)
}

func (m *Manager) Upgrade(yes,autoSnapshot bool) error {
	return m.runTransaction("upgrade",nil,yes,true,autoSnapshot)
}

func (m *Manager) runTransaction(action string,requested []string,yes,upgrade,autoSnapshot bool) error {
	if err:=m.requirePrivileges(action);err!=nil{return err}
	return withLock(m.Paths.State,func() error{
		idx,err:=m.index();if err!=nil{return err}
		db,err:=store.LoadDBFor(m.User);if err!=nil{return err}
		if config.IsHardcoreRepository(){if _,err:=m.syncLegacyPackages(&db);err!=nil{return err}}
		if db.Release==""{db.Release=idx.Release;db.ABI=idx.ABI}
		if db.Release!=idx.Release{return fmt.Errorf("installed release %s differs from repository %s; use explicit release upgrade",db.Release,idx.Release)}
		if db.ABI==""{db.ABI=idx.ABI}
		plan,err:=m.resolve(idx,db,requested,upgrade);if err!=nil{return err}
		if len(plan.Packages)==0{fmt.Println("Nothing to do.");return store.SaveDBFor(m.User,db)}
		if !yes{printInstallPlan(plan,db);if !confirm("Continue? [y/N] "){fmt.Println("Aborted.");return nil}}
		snapshotID := ""
		if autoSnapshot && !m.User {
			snapshotID, err = CreateSnapshot(m)
			if err != nil {
				return fmt.Errorf("create pre-transaction snapshot: %w", err)
			}
		}
		tx, err := m.startTransaction(action,namesFromPackages(plan.Packages),snapshotID); if err != nil { return err }
		staged,err:=m.prepare(plan.Packages)
		if err!=nil{return m.finishFailed(tx,err)}
		defer func() {
			if cleanupErr := cleanupStaged(staged); cleanupErr != nil {
				fmt.Fprintf(os.Stderr, "yspm: staging cleanup failed: %v\n", cleanupErr)
			}
		}()
		if err:=m.validateConflicts(staged,db);err!=nil{return m.finishFailed(tx,err)}
		rollback:=&transactionRollback{}
		for _,sp:=range staged{
			old:=db.Packages[sp.Pkg.Name]
			installed,applyErr:=m.applyStagedPackage(sp,db,rollback,containsName(plan.Requested,sp.Pkg.Name)||old.Explicit)
			if applyErr!=nil{return m.finishFailedWithRollback(tx, rollback, applyErr)}
			db.Packages[sp.Pkg.Name]=installed
		}
		if err:=store.SaveDBFor(m.User,db);err!=nil{return m.finishFailedWithRollback(tx, rollback, err)}
		return m.finishCommitted(tx, rollback.finalize())
	})
}

func (m *Manager) resolve(idx model.Index, db model.Database, requested []string, upgrade bool) (resolvedPlan, error) {
	roots := append([]string(nil), requested...)
	if upgrade {
		var upgradeNames []string
		for name, installed := range db.Packages {
			candidate, err := m.findSatisfying(name, "", idx)
			if err == nil && packageNeedsUpgrade(candidate, installed, idx) {
				upgradeNames = append(upgradeNames, name)
			}
		}
		sort.Strings(upgradeNames)
		roots = append(roots, upgradeNames...)
	}

	selected := map[string]model.Package{}
	const maxResolverPasses = 1024
	for pass := 0; pass < maxResolverPasses; pass++ {
		queue := append([]string(nil), roots...)
		selectedKeys := make([]string, 0, len(selected))
		for key := range selected {
			selectedKeys = append(selectedKeys, key)
		}
		sort.Strings(selectedKeys)
		for _, key := range selectedKeys {
			p := selected[key]
			for _, dependency := range p.Dependencies {
				queue = append(queue, string(dependency))
			}
			queue = append(queue, p.SharedRequires...)
		}

		constraints := map[string][]string{}
		packageConstraints := map[string][]string{}
		providerByRequest := map[string]string{}
		nextSelected := map[string]model.Package{}
		seen := map[string]bool{}
		var resolutionErr error

		for len(queue) > 0 {
			expr := queue[0]
			queue = queue[1:]
			r := parseDependency(expr)
			requestKey := r.Name + "@" + r.Arch
			constraints[requestKey] = append(constraints[requestKey], r.Op+r.Version)
			if seen[expr] {
				continue
			}
			seen[expr] = true

			p, err := m.chooseWithConstraints(r, constraints[requestKey], idx)
			if err != nil {
				if resolutionErr == nil {
					resolutionErr = fmt.Errorf("resolve %q: %w", expr, err)
				}
				continue
			}

			packageKey := p.Name + ":" + p.Architecture
			packageConstraints[packageKey] = append(packageConstraints[packageKey], constraints[requestKey]...)
			if !allSatisfied(p.Version, packageConstraints[packageKey]) {
				resolved, resolveErr := m.chooseWithConstraints(
					dependencyRequest{Name: p.Name, Arch: p.Architecture},
					packageConstraints[packageKey],
					idx,
				)
				if resolveErr != nil {
					if resolutionErr == nil {
						resolutionErr = fmt.Errorf(
							"conflicting dependency constraints for %s (%s): %w",
							p.Name, strings.Join(packageConstraints[packageKey], ", "), resolveErr,
						)
					}
					continue
				}
				p = resolved
			}

			nextSelected[packageKey] = p
			providerByRequest[requestKey] = packageKey
		}

		// Rebuild the graph whenever a selected package changes. This drops
		// dependencies and constraints contributed by superseded versions
		// before they can poison the next resolution pass.
		if !samePackageSelections(selected, nextSelected) {
			selected = nextSelected
			continue
		}
		if resolutionErr != nil {
			return resolvedPlan{}, resolutionErr
		}

		reachable := map[string]bool{}
		var visit func(string) error
		visit = func(expr string) error {
			r := parseDependency(expr)
			requestKey := r.Name + "@" + r.Arch
			packageKey, ok := providerByRequest[requestKey]
			if !ok {
				return fmt.Errorf("dependency %q has no selected provider", expr)
			}
			if reachable[packageKey] {
				return nil
			}
			p, ok := selected[packageKey]
			if !ok {
				return fmt.Errorf("dependency %q selected missing package %s", expr, packageKey)
			}
			reachable[packageKey] = true
			for _, dependency := range p.Dependencies {
				if err := visit(string(dependency)); err != nil {
					return err
				}
			}
			for _, dependency := range p.SharedRequires {
				if err := visit(dependency); err != nil {
					return err
				}
			}
			return nil
		}
		for _, root := range roots {
			if err := visit(root); err != nil {
				return resolvedPlan{}, err
			}
		}

		var packages []model.Package
		for packageKey, p := range selected {
			if !reachable[packageKey] {
				continue
			}
			current, installed := db.Packages[p.Name]
			if !installed || packageNeedsUpgrade(p, current, idx) {
				packages = append(packages, p)
			}
		}
		sort.Slice(packages, func(i, j int) bool { return packages[i].Name < packages[j].Name })
		plannedNames := make(map[string]bool, len(packages))
		for _, p := range packages {
			plannedNames[p.Name] = true
		}
		for _, p := range packages {
			for _, conflict := range p.Conflicts {
				if _, installed := db.Packages[conflict]; installed &&
					!plannedNames[conflict] && !containsString(p.Replaces, conflict) {
					return resolvedPlan{}, fmt.Errorf("%s conflicts with installed package %s", p.Name, conflict)
				}
				if plannedNames[conflict] {
					return resolvedPlan{}, fmt.Errorf("%s conflicts with %s in transaction", p.Name, conflict)
				}
			}
		}
		return resolvedPlan{Packages: packages, Requested: requested}, nil
	}
	return resolvedPlan{}, fmt.Errorf("dependency resolution did not converge after %d passes", maxResolverPasses)
}

func samePackageSelections(a, b map[string]model.Package) bool {
	if len(a) != len(b) {
		return false
	}
	for key, left := range a {
		right, ok := b[key]
		if !ok ||
			left.Name != right.Name ||
			left.Architecture != right.Architecture ||
			left.Version != right.Version ||
			left.Revision != right.Revision ||
			left.ABI != right.ABI ||
			left.Format != right.Format ||
			left.SHA256 != right.SHA256 {
			return false
		}
	}
	return true
}

func packageNeedsUpgrade(candidate model.Package, installed model.InstalledPackage, idx model.Index) bool {
	if compareVersion(candidate.Version, installed.Version) > 0 || candidate.Revision > installed.Revision {
		return true
	}
	candidateABI := candidate.ABI
	if candidateABI == "" {
		candidateABI = idx.ABI
	}
	if candidateABI != installed.ABI || candidate.Architecture != installed.Architecture || candidate.Format != installed.Format {
		return true
	}
	return candidate.SHA256 != installed.Checksum
}

func (m *Manager) chooseWithConstraints(r dependencyRequest,constraints []string,idx model.Index)(model.Package,error){
	for _,alt:=range strings.Split(r.Name,"|"){
		alt=strings.TrimSpace(alt)
		if alt==""{continue}
		var candidates []model.Package
		for _,p:=range idx.Packages{
			if !m.packageUsable(p,firstNonEmpty(r.Arch,m.arch),idx){continue}
			if p.Format==repo.HardcorePackageFormat {
				hydrated,e:=m.hydrateHardcorePackage(p);if e!=nil{continue};p=hydrated
			}
			if !matchesNameOrProvide(p,alt){continue}
			if !allSatisfied(p.Version,constraints){continue}
			if p.ABI!=""&&idx.ABI!=""&&p.ABI!=idx.ABI{continue}
			candidates=append(candidates,p)
		}
		if len(candidates)>0{
			sort.Slice(candidates,func(i,j int)bool{
				c:=compareVersion(candidates[i].Version,candidates[j].Version)
				if c==0{return candidates[i].Revision>candidates[j].Revision};return c>0
			})
			return candidates[0],nil
		}
	}
	return model.Package{},fmt.Errorf("no candidate satisfies %s (%s)",r.Name,strings.Join(constraints,", "))
}

func (m *Manager) findSatisfying(name,constraint string,idx model.Index)(model.Package,error){
	r:=parseDependency(name);if constraint!=""{r.Op,r.Version=parseConstraint(constraint)}
	return m.chooseWithConstraints(r,[]string{r.Op+r.Version},idx)
}

func (m *Manager) packageUsable(p model.Package,arch string,idx model.Index)bool{
	if p.OS!=""&&p.OS!="linux"{return false}
	if !repo.SupportsArchitecture(p,arch){
		if !config.ForeignArchitectures()[config.NormalizeArch(p.Architecture)]{return false}
	}
	if idx.ABI!=""&&p.ABI!=""&&p.ABI!=idx.ABI{return false}
	return true
}

func matchesNameOrProvide(p model.Package,want string)bool{
	if p.Name==want{return true}
	for _,x:=range p.Provides{if x==want{return true}}
	for _,x:=range p.SharedProvides{if x==want{return true}}
	return false
}

func parseDependency(s string) dependencyRequest {
	s = strings.TrimSpace(s)
	arch := ""

	op, _ := parseConstraint(s)
	opIndex := -1
	if op != "" {
		opIndex = strings.Index(s, op)
	}
	if colon := strings.LastIndex(s, ":"); colon > 0 {
		candidateEnd := len(s)
		if opIndex >= 0 && colon < opIndex {
			candidateEnd = opIndex
		}
		candidate := strings.TrimSpace(s[colon+1 : candidateEnd])
		if isArchitectureSuffix(candidate) {
			arch = config.NormalizeArch(candidate)
			if opIndex >= 0 && colon < opIndex {
				s = strings.TrimSpace(s[:colon] + s[candidateEnd:])
			} else {
				s = strings.TrimSpace(s[:colon])
			}
		}
	}
	op, ver := parseConstraint(s)
	name := s
	if op != "" {
		opIndex = strings.Index(s, op)
		name = strings.TrimSpace(s[:opIndex])
		ver = strings.TrimSpace(s[opIndex+len(op):])
	}
	return dependencyRequest{Name: name, Op: op, Version: ver, Arch: arch}
}

func isArchitectureSuffix(value string) bool {
	normalized := config.NormalizeArch(value)
	switch normalized {
	case "x86_64", "aarch64", "i386", "armv7", "riscv64", "ppc64le", "s390x", "loongarch64", "armv6l":
		return true
	default:
		return config.ForeignArchitectures()[normalized]
	}
}
func parseConstraint(s string)(string,string){
	for _,op:=range []string{"!=",">=","<=","=","<",">"}{if i:=strings.Index(s,op);i>0{return op,strings.TrimSpace(s[i+len(op):])}}
	return "",""
}
func allSatisfied(v string,cs []string)bool{for _,c:=range cs{if op,ver:=parseConstraint("x"+c);op!=""&&!satisfies(v,op+ver){return false}};return true}
func satisfies(v,c string)bool{if c==""{return true};op,ver:=parseConstraint("x"+c);switch op{case "=":return compareVersion(v,ver)==0;case "!=":return compareVersion(v,ver)!=0;case ">":return compareVersion(v,ver)>0;case ">=":return compareVersion(v,ver)>=0;case "<":return compareVersion(v,ver)<0;case "<=":return compareVersion(v,ver)<=0};return true}

func (m *Manager) prepare(pkgs []model.Package)([]stagedPackage,error){
	for _, p := range pkgs {
		if err := repo.ValidateInstallPackage(p); err != nil {
			return nil, fmt.Errorf("refusing to stage package %q: %w", p.Name, err)
		}
	}
	if err:=os.MkdirAll(m.Paths.Cache,0o755);err!=nil{return nil,err};if err:=os.MkdirAll(m.Paths.Staging,0o755);err!=nil{return nil,err}
	sem:=make(chan struct{},4);results:=make([]stagedPackage,len(pkgs));var wg sync.WaitGroup;errCh:=make(chan error,len(pkgs))
	for i,p:=range pkgs{wg.Add(1);go func(){defer wg.Done();sem<-struct{}{};defer func(){<-sem}()
		sp:=stagedPackage{Pkg:p,Scripts:map[string]string{}};archive:=filepath.Join(m.Paths.Cache,packageFilename(p))
		if p.URL==""&&p.Kind!="meta"{errCh<-fmt.Errorf("package %s has no URL",p.Name);return}
		valid:=false
		if info, err := os.Lstat(archive); err == nil && info.Mode().IsRegular() && p.SHA256 != "" {
			valid = repo.VerifySHA256(archive, p.SHA256) == nil
		}
		if p.Kind != "meta" && !valid {
			if err := repo.Download(p.URL, archive); err != nil {
				errCh <- fmt.Errorf("download %s: %w", p.Name, err)
				return
			}
			if err := repo.VerifySHA256(archive, p.SHA256); err != nil {
				if cleanupErr := os.Remove(archive); cleanupErr != nil && !os.IsNotExist(cleanupErr) {
					err = errors.Join(err, fmt.Errorf("remove invalid archive %s: %w", archive, cleanupErr))
				}
				errCh <- fmt.Errorf("verify %s: %w", p.Name, err)
				return
			}
		}
		stage,err:=os.MkdirTemp(m.Paths.Staging,p.Name+"-*");if err!=nil{errCh<-err;return};sp.Stage=stage;sp.CleanupStage=stage;sp.Archive=archive
		// Register staging immediately so every later error path can clean it.
		results[i] = sp
		if p.Kind!="meta"{
			if p.Format==repo.HardcorePackageFormat {
				data,e:=repo.InspectHardcoreArchive(archive);if e!=nil{errCh<-e;return}
				p.Version=data.Package.Version
				p.Dependencies=data.Package.Dependencies
				p.Kind="system";p.OS="linux";p.Format=repo.HardcorePackageFormat;p.Architecture=m.arch
				sp.Pkg=p
				sp.HardcoreLegacy=true
				sp.Scripts["install"]=data.InstallScript
				sp.Scripts["uninstall"]=data.UninstallScript
				if err:=repo.ExtractArchive(archive,"tar",stage);err!=nil{errCh<-err;return}
			} else if p.Format=="yspkg"||strings.HasSuffix(strings.ToLower(p.URL),".yspkg"){
				data,e:=repo.ReadPackageData(archive);if e!=nil{errCh<-e;return};sp.Scripts=data.Scripts
				sp.Manifest,e=repo.ListPackageFiles(archive);if e!=nil{errCh<-e;return}
				if err:=repo.ExtractPackage(archive,stage);err!=nil{errCh<-err;return}
			}else{
				rawStage:=stage
				if p.Kind=="appimage"||p.Format=="appimage"{
					name:=filepath.Base(p.Entry);if name==""||name=="."{name=p.Name+".AppImage"}
					if err:=copyNode(archive,filepath.Join(rawStage,name));err!=nil{errCh<-err;return}
				}else{
					if err:=repo.ExtractArchive(archive,p.Format,rawStage);err!=nil{errCh<-err;return}
				}
				entryRel:=""
				if p.Entry!=""&&! (p.Kind=="appimage"||p.Format=="appimage"){
					entry,err:=repo.FindEntry(rawStage,p.Entry);if err!=nil{errCh<-fmt.Errorf("locate executable for %s: %w",p.Name,err);return}
					var relErr error
					entryRel, relErr = filepath.Rel(rawStage, entry)
					if relErr != nil { errCh <- fmt.Errorf("compute executable path for %s: %w", p.Name, relErr); return }
				}else if p.Kind=="appimage"||p.Format=="appimage"{entryRel=filepath.Base(p.Entry);if entryRel==""||entryRel=="."{entryRel=p.Name+".AppImage"}}
				rootTree:=filepath.Join(rawStage,"root")
				if err:=os.MkdirAll(filepath.Join(rootTree,"opt","yspm","packages",p.Name,p.Version),0o755);err!=nil{errCh<-err;return}
				optDir:=filepath.Join(rootTree,"opt","yspm","packages",p.Name,p.Version)
				entries,e:=os.ReadDir(rawStage);if e!=nil{errCh<-e;return}
				for _,en:=range entries{if en.Name()=="root"{continue};if err:=os.Rename(filepath.Join(rawStage,en.Name()),filepath.Join(optDir,en.Name()));err!=nil{errCh<-err;return}}
				command:=p.Command;if command==""{command=p.Name}
				if entryRel!=""{
					link:=filepath.Join(rootTree,"usr","local","bin",command);if err:=os.MkdirAll(filepath.Dir(link),0o755);err!=nil{errCh<-err;return}
					target:=filepath.ToSlash("/opt/yspm/packages/"+p.Name+"/"+p.Version+"/"+entryRel);if err:=os.Symlink(target,link);err!=nil{errCh<-err;return}
				}
				if p.Desktop||p.Kind=="app"||p.Kind=="appimage"{
					desktopDir:=filepath.Join(rootTree,"usr","share","applications");if err:=os.MkdirAll(desktopDir,0o755);err!=nil{errCh<-err;return}
					dname:=p.DesktopName;if dname==""{dname=p.Name}
					cats:=strings.Join(p.Categories,";");if cats==""{cats="Utility;"}
					desktop:=fmt.Sprintf("[Desktop Entry]\\nType=Application\\nName=%s\\nComment=%s\\nExec=%s %%U\\nTerminal=false\\nCategories=%s\\n",escapeDesktopText(dname),escapeDesktopText(p.Description),command,cats)
					if err:=os.WriteFile(filepath.Join(desktopDir,p.Name+".desktop"),[]byte(desktop),0o644);err!=nil{errCh<-err;return}
				}
				sp.Stage = rootTree
				sp.Legacy=true;sp.Command=command;sp.InstallDir=filepath.Join(m.Paths.Root,"opt","yspm","packages",p.Name,p.Version)
			}
		}
		sp.Manifest,err=repo.Manifest(sp.Stage);if err!=nil{errCh<-err;return}
		results[i]=sp
	}()}
	wg.Wait();close(errCh);for e:=range errCh{cleanupErr := cleanupStaged(results); return nil, errors.Join(e, cleanupErr)};return results,nil
}

func (m *Manager) validateConflicts(staged []stagedPackage,db model.Database)error{
	owners:=map[string]string{}
	for name,p:=range db.Packages{for _,f:=range p.Files{owners[f]=name};for _,e:=range p.Manifest{if e.Path!=""{owners[e.Path]=name}}}
	for _,sp:=range staged{
		for _,e:=range sp.Manifest{
			if e.Type=="dir"{continue};if owner,ok:=owners[e.Path];ok&&owner!=sp.Pkg.Name&&!containsString(sp.Pkg.Replaces,owner){return fmt.Errorf("file conflict: %s is owned by %s",e.Path,owner)}
		}
	}
	return nil
}

type rollbackEntry struct {
	target, backup string
}

type transactionRollback struct {
	entries []rollbackEntry
}

func (r *transactionRollback) rollback() error {
	var failures []error
	for i := len(r.entries) - 1; i >= 0; i-- {
		e := r.entries[i]
		if err := os.RemoveAll(e.target); err != nil {
			failures = append(failures, fmt.Errorf("remove %s: %w", e.target, err))
		}
		if e.backup != "" {
			if err := os.MkdirAll(filepath.Dir(e.target), 0o755); err != nil {
				failures = append(failures, fmt.Errorf("recreate parent for %s: %w", e.target, err))
				continue
			}
			if err := os.Rename(e.backup, e.target); err != nil {
				failures = append(failures, fmt.Errorf("restore %s from %s: %w", e.target, e.backup, err))
			}
		}
	}
	return errors.Join(failures...)
}

func (r *transactionRollback) finalize() error {
	var failures []error
	for _, e := range r.entries {
		if e.backup != "" {
			if err := os.RemoveAll(e.backup); err != nil {
				failures = append(failures, fmt.Errorf("remove rollback backup %s: %w", e.backup, err))
			}
		}
	}
	return errors.Join(failures...)
}

func (m *Manager) commitPackage(sp stagedPackage,db model.Database,rb *transactionRollback)error{
	for _,e:=range sp.Manifest{
		if e.Type=="dir"{continue}
		rel:=filepath.Clean(filepath.FromSlash(e.Path));if filepath.IsAbs(rel)||rel==".."||strings.HasPrefix(rel,".."+string(os.PathSeparator)){return fmt.Errorf("unsafe package path %q",e.Path)}
		src:=filepath.Join(sp.Stage,rel);target:=filepath.Join(m.Paths.Root,rel)
		if !pathutil.WithinResolved(m.Paths.Root,target){return fmt.Errorf("package path escapes root through a symlink: %s",e.Path)}
		if err:=os.MkdirAll(filepath.Dir(target),0o755);err!=nil{return err}
		if _,err:=os.Lstat(target);err==nil{
			if _,ok:=ownerForPath(db,e.Path);!ok&&!isConfig(sp.Pkg,e.Path){
				return fmt.Errorf("refusing to overwrite unowned file %s",e.Path)
			}

			if isConfig(sp.Pkg,e.Path){
				currentHash, hashErr := hashPath(target)
				if hashErr != nil {
					return fmt.Errorf("hash existing config %s: %w", e.Path, hashErr)
				}
				if old,ok:=findPreviousConfigHash(db,e.Path);ok&&currentHash==old{
					backup:=filepath.Join(sp.Stage,".backup",rel);if err:=os.MkdirAll(filepath.Dir(backup),0o755);err!=nil{return err};if err:=os.Rename(target,backup);err!=nil{return err};rb.entries=append(rb.entries,rollbackEntry{target:target,backup:backup})
				}else{
					dist:=target+".yspm-dist"
					distStage:=filepath.Join(sp.Stage,".yspm-dist",rel)
					if err:=os.MkdirAll(filepath.Dir(distStage),0o755);err!=nil{return err}
					if err:=copyNode(src,distStage);err!=nil{return err}
					distBackup:=filepath.Join(sp.Stage,".backup-yspm-dist",rel)
					if _,err:=os.Lstat(dist);err==nil{
						if err:=os.MkdirAll(filepath.Dir(distBackup),0o755);err!=nil{return err}
						if err:=os.Rename(dist,distBackup);err!=nil{return err}
						rb.entries=append(rb.entries,rollbackEntry{target:dist,backup:distBackup})
					}else if !os.IsNotExist(err){return err}
					if err:=os.Rename(distStage,dist);err!=nil{return err}
					rb.entries=append(rb.entries,rollbackEntry{target:dist})
					continue
				}
			}else{
				backup:=filepath.Join(sp.Stage,".backup",rel);if err:=os.MkdirAll(filepath.Dir(backup),0o755);err!=nil{return err};if err:=os.Rename(target,backup);err!=nil{return err};rb.entries=append(rb.entries,rollbackEntry{target:target,backup:backup})
			}
		}else if !os.IsNotExist(err){return err}
		if err:=os.Rename(src,target);err!=nil{
			if copyErr:=copyNodeFallback(src,target,copyNode,os.RemoveAll);copyErr!=nil{return copyErr}
		}
		rb.entries=append(rb.entries,rollbackEntry{target:target})
	}
	return nil
}

func copyNodeFallback(src, dst string, copy func(string, string) error, remove func(string) error) error {
	if err := copy(src, dst); err != nil {
		if cleanupErr := os.RemoveAll(dst); cleanupErr != nil {
			return errors.Join(err, fmt.Errorf("clean incomplete destination %s: %w", dst, cleanupErr))
		}
		return err
	}
	// Keep the complete destination if source cleanup fails. RemoveAll may
	// already have removed part of a directory, so deleting the copy could
	// turn a recoverable duplicate into data loss.
	if err := remove(src); err != nil {
		return fmt.Errorf("remove staged source %s after copy: %w", src, err)
	}
	return nil
}

func copyNode(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		if err := os.RemoveAll(dst); err != nil {
			return err
		}
		return os.Symlink(target, dst)
	}
	if info.IsDir() {
		if err := os.MkdirAll(dst, info.Mode().Perm()); err != nil {
			return err
		}
		children, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, child := range children {
			if err := copyNode(filepath.Join(src, child.Name()), filepath.Join(dst, child.Name())); err != nil {
				return err
			}
		}
		return os.Chmod(dst, info.Mode().Perm())
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		if closeErr := in.Close(); closeErr != nil {
			return errors.Join(err, fmt.Errorf("close copy source: %w", closeErr))
		}
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeOutErr := out.Close()
	closeInErr := in.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeOutErr != nil {
		return closeOutErr
	}
	if closeInErr != nil {
		return closeInErr
	}
	return nil
}

func (m *Manager) applyStagedPackage(sp stagedPackage, db model.Database, rb *transactionRollback, explicit bool) (model.InstalledPackage, error) {
	if err := m.runScript(sp, "preinstall"); err != nil {
		return model.InstalledPackage{}, err
	}
	if err := m.commitPackage(sp, db, rb); err != nil {
		return model.InstalledPackage{}, err
	}
	hook := "postinstall"
	if sp.HardcoreLegacy {
		hook = "install"
	}
	if err := m.runScript(sp, hook); err != nil {
		return model.InstalledPackage{}, err
	}
	if err := ApplyServices(m, sp.Pkg); err != nil {
		return model.InstalledPackage{}, err
	}
	if err := ApplyTriggers(m, sp.Pkg); err != nil {
		return model.InstalledPackage{}, err
	}
	installed := m.installedFromStage(sp)
	installed.Explicit = explicit
	return installed, nil
}

func (m *Manager) installedFromStage(sp stagedPackage)model.InstalledPackage{
	hashes:=map[string]string{};configs:=map[string]string{};files:=[]string{}
	for _,e:=range sp.Manifest{if e.Type!="dir"{files=append(files,e.Path);if e.Type=="file"{hashes[e.Path]=e.SHA256;if isConfig(sp.Pkg,e.Path){configs[e.Path]=e.SHA256}}}}
	return model.InstalledPackage{Name:sp.Pkg.Name,Version:sp.Pkg.Version,Revision:sp.Pkg.Revision,Kind:sp.Pkg.Kind,Format:sp.Pkg.Format,Architecture:sp.Pkg.Architecture,ABI:sp.Pkg.ABI,Dependencies:append([]model.Dependency(nil),sp.Pkg.Dependencies...),InstallDir:sp.InstallDir,Command:sp.Command,Files:files,Manifest:sp.Manifest,FileHashes:hashes,ConfigHashes:configs,Checksum:sp.Pkg.SHA256,Explicit:false,Services:sp.Pkg.Services,Hooks:copyHooks(sp.Scripts),InstalledAt:time.Now()}
}

func isConfig(p model.Package,path string)bool{for _,x:=range p.ConfigFiles{if filepath.ToSlash(x)==filepath.ToSlash(path){return true}};return false}
func findPreviousConfigHash(db model.Database,path string)(string,bool){for _,p:=range db.Packages{if h,ok:=p.ConfigHashes[path];ok{return h,true}};return "",false}
func hashPath(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func (m *Manager) runScript(sp stagedPackage,name string)error{
	script:=strings.TrimSpace(sp.Scripts[name]);if script==""{return nil}
	tmp:=filepath.Join(sp.Stage,".script-"+name);if err:=os.WriteFile(tmp,[]byte(script),0o700);err!=nil{return err};defer os.Remove(tmp)
	cmd:=exec.Command("/bin/sh",tmp);cmd.Env=append(os.Environ(),"YSPM_ROOT="+m.Paths.Root,"YSPM_PACKAGE="+sp.Pkg.Name,"YSPM_VERSION="+sp.Pkg.Version)
	cmd.Dir=m.Paths.Root
	out,err:=cmd.CombinedOutput();if err!=nil{return fmt.Errorf("%s hook for %s failed: %w: %s",name,sp.Pkg.Name,err,strings.TrimSpace(string(out)))};return nil
}

func (m *Manager) RemoveMany(names []string, yes, autoSnapshot bool) error {
	if err := m.requirePrivileges("remove"); err != nil {
		return err
	}
	return withLock(m.Paths.State, func() error {
		return m.removeManyLocked(names, yes, autoSnapshot)
	})
}

func (m *Manager) removeManyLocked(names []string, yes, autoSnapshot bool) error {
	db, err := store.LoadDBFor(m.User)
	if err != nil {
		return err
	}
	idx, err := m.index()
	if err != nil {
		return err
	}
	if db.Release != "" && db.Release != idx.Release {
		return fmt.Errorf("installed release %s differs from repository %s", db.Release, idx.Release)
	}
	if config.IsHardcoreRepository() {
		if _, err := m.syncLegacyPackages(&db); err != nil {
			return err
		}
	}
	for _, name := range names {
		if _, ok := db.Packages[name]; !ok {
			return fmt.Errorf("package %q is not installed", name)
		}
	}
	for _, name := range names {
		for otherName, other := range db.Packages {
			if otherName == name || containsName(names, otherName) {
				continue
			}
			if dependsOn(other.Dependencies, name) {
				return fmt.Errorf("cannot remove %q: installed package %q depends on it", name, otherName)
			}
		}
	}
	if !yes {
		fmt.Printf("Remove %s? [y/N] ", strings.Join(names, ", "))
		if !confirm("") {
			fmt.Println("Aborted.")
			return nil
		}
	}
	if autoSnapshot && !m.User {
		if _, err := CreateSnapshot(m); err != nil {
			return fmt.Errorf("create pre-removal snapshot: %w", err)
		}
	}
	tx, err := m.startTransaction("remove", names, "")
	if err != nil {
		return err
	}
	rb := &transactionRollback{}
	for _, name := range names {
		p := db.Packages[name]
		if p.Format == repo.HardcorePackageFormat {
			if err := m.runRemovalHook(tx, rb, p, "uninstall"); err != nil {
				return err
			}
		} else if err := m.runRemovalHook(tx, rb, p, "preremove"); err != nil {
			return err
		}
		if err := RemovePackageFiles(m, p, rb); err != nil {
			return m.finishFailedWithRollback(tx, rb, err)
		}
		if err := DisableServices(m, p.Services); err != nil {
			return m.finishFailedWithRollback(tx, rb, err)
		}
		if p.Format != repo.HardcorePackageFormat {
			if err := m.runInstalledHook(p, "postremove"); err != nil {
				return m.finishFailedWithRollback(tx, rb, err)
			}
		}
		delete(db.Packages, name)
	}
	if err := store.SaveDBFor(m.User, db); err != nil {
		return m.finishFailedWithRollback(tx, rb, err)
	}
	return m.finishCommitted(tx, rb.finalize())
}

func (m *Manager) runRemovalHook(tx model.Transaction, rb *transactionRollback, p model.InstalledPackage, name string) error {
	if err := m.runInstalledHook(p, name); err != nil {
		return m.finishFailedWithRollback(tx, rb, err)
	}
	return nil
}

func (m *Manager) runInstalledHook(p model.InstalledPackage,name string) error {
	script := strings.TrimSpace(p.Hooks[name])
	if script == "" { return nil }
	tmpDir := filepath.Join(m.Paths.State, "hooks")
	if err := os.MkdirAll(tmpDir, 0o755); err != nil { return err }
	f, err := os.CreateTemp(tmpDir, "hook-*")
	if err != nil { return err }
	path := f.Name()
	defer os.Remove(path)
	if _, err := f.WriteString(script); err != nil {
		if closeErr := f.Close(); closeErr != nil { return errors.Join(err, fmt.Errorf("close hook file: %w", closeErr)) }
		return err
	}
	if err := f.Chmod(0o700); err != nil {
		if closeErr := f.Close(); closeErr != nil { return errors.Join(err, fmt.Errorf("close hook file: %w", closeErr)) }
		return err
	}
	if err := f.Close(); err != nil { return err }
	cmd := exec.Command("/bin/sh", path)
	cmd.Env = append(os.Environ(), "YSPM_ROOT="+m.Paths.Root, "YSPM_PACKAGE="+p.Name, "YSPM_VERSION="+p.Version)
	cmd.Dir = m.Paths.Root
	out, err := cmd.CombinedOutput()
	if err != nil { return fmt.Errorf("%s hook for %s failed: %w: %s", name, p.Name, err, strings.TrimSpace(string(out))) }
	return nil
}
func copyHooks(in map[string]string) map[string]string {
	if len(in)==0 { return nil }
	out:=make(map[string]string,len(in))
	for k,v:=range in { out[k]=v }
	return out
}

func (m *Manager) Autoremove(yes, autoSnapshot bool) error {
	if err := m.requirePrivileges("autoremove"); err != nil {
		return err
	}
	// Keep candidate discovery and removal under the same transaction lock.
	// Otherwise a concurrent install could make a package explicit after it
	// was selected for autoremove but before RemoveMany acquires the lock.
	return withLock(m.Paths.State, func() error {
		for {
			db, err := store.LoadDBFor(m.User)
			if err != nil {
				return err
			}
			var candidates []string
			for name, pkg := range db.Packages {
				if pkg.Explicit {
					continue
				}
				needed := false
				for otherName, other := range db.Packages {
					if otherName != name && dependsOn(other.Dependencies, name) {
						needed = true
						break
					}
				}
				if !needed {
					candidates = append(candidates, name)
				}
			}
			if len(candidates) == 0 {
				fmt.Println("No automatically installed packages can be removed.")
				return nil
			}
			sort.Strings(candidates)
			if err := m.removeManyLocked(candidates, yes, autoSnapshot); err != nil {
				return err
			}
			if !yes {
				return nil
			}
		}
	})
}

func (m *Manager) Clean()error{if err:=os.RemoveAll(m.Paths.Cache);err!=nil{return err};fmt.Println("Package cache cleaned.");return nil}

func (m *Manager) Check()error{
	db,err:=store.LoadDBFor(m.User);if err!=nil{return err}
	if config.IsHardcoreRepository(){if _,err:=m.syncLegacyPackages(&db);err!=nil{return err}}
	problems:=0
	for name,p:=range db.Packages{
		for _,e:=range p.Manifest{
			if e.Type=="dir"{continue}
			target:=filepath.Join(m.Paths.Root,filepath.FromSlash(e.Path))
			_,err:=os.Lstat(target)
			if os.IsNotExist(err){fmt.Printf("%s: missing %s\n",name,e.Path);problems++;continue}
			if err!=nil{fmt.Printf("%s: cannot stat %s: %v\n",name,e.Path,err);problems++;continue}
			if e.Type=="symlink"{got,err:=os.Readlink(target);if err!=nil||got!=e.LinkTarget{fmt.Printf("%s: symlink mismatch %s\n",name,e.Path);problems++};continue}
			if e.Type=="file"&&e.SHA256!=""&&p.ConfigHashes[e.Path]==""{
				got, hashErr := hashPath(target)
				if hashErr != nil {
					fmt.Printf("%s: cannot hash %s: %v\n", name, e.Path, hashErr)
					problems++
					continue
				}
				if !strings.EqualFold(got,e.SHA256){fmt.Printf("%s: modified %s\n",name,e.Path);problems++}
			}
		}
	}
	if problems>0{return fmt.Errorf("integrity check found %d problem(s)",problems)};fmt.Println("Package database looks consistent.");return nil
}

func (m *Manager) History()error{db,err:=store.LoadDBFor(m.User);if err!=nil{return err};for i:=len(db.Transactions)-1;i>=0;i--{t:=db.Transactions[i];fmt.Printf("%-16s %-8s %-10s %s\n",t.ID,t.Status,t.Action,t.StartedAt.Format(time.RFC3339))};return nil}
func (m *Manager) Transaction(id string)error{t,err:=store.GetTransactionFor(m.User,id);if err!=nil{return err};fmt.Printf("ID: %s\nAction: %s\nStatus: %s\nStarted: %s\n",t.ID,t.Action,t.Status,t.StartedAt.Format(time.RFC3339));if !t.FinishedAt.IsZero(){fmt.Printf("Finished: %s\n",t.FinishedAt.Format(time.RFC3339))};if t.Error!=""{fmt.Printf("Error: %s\n",t.Error)};return nil}
func (m *Manager) Release()error{db,err:=store.LoadDBFor(m.User);if err!=nil{return err};idx,err:=m.index();if err!=nil{return err};fmt.Printf("Installed release: %s\nRepository release: %s\nABI: %s\nPackages installed: %d\n",db.Release,idx.Release,valueOr(db.ABI,"none"),len(db.Packages));return nil}

func validateReleaseTarget(requested, actual string) error {
	if strings.TrimSpace(requested) == "" || strings.TrimSpace(actual) == "" {
		return errors.New("requested release and repository release must be non-empty")
	}
	if strings.TrimSpace(requested) != strings.TrimSpace(actual) {
		return fmt.Errorf("requested release %s but repository index declares release %s", requested, actual)
	}
	return nil
}

func (m *Manager) UpgradeRelease(release string, yes, autoSnapshot bool) error {
	if err := m.requirePrivileges("release upgrade"); err != nil {
		return err
	}
	return withLock(m.Paths.State, func() error {
		db, err := store.LoadDBFor(m.User)
		if err != nil {
			return err
		}
		if db.Release == release {
			return errors.New("requested release is already installed")
		}
		source := config.ReleaseRepositoryURL(release)
		fmt.Printf("Loading release %s from %s\n", release, source)

		idx, rawIndex, signature, err := repo.FetchIndexData(source)
		if err != nil {
			return err
		}
		if err := repo.ValidateStableIndex(idx); err != nil {
			return err
		}
		if err := validateReleaseTarget(release, idx.Release); err != nil {
			return err
		}
		if !yes {
			fmt.Printf("Upgrade release %s -> %s? [y/N] ", db.Release, release)
			if !confirm("") {
				return nil
			}
		}
		oldRepo := m.repository
		m.repository = source
		restoreRepository := true
		defer func() {
			if restoreRepository {
				m.repository = oldRepo
			}
		}()

		plan, err := m.resolve(idx, db, nil, true)
		if err != nil {
			return fmt.Errorf("release resolution failed: %w", err)
		}

		snapshotID := ""
		if autoSnapshot && !m.User {
			snapshotID, err = CreateSnapshot(m)
			if err != nil {
				return fmt.Errorf("create pre-release-upgrade snapshot: %w", err)
			}
		}
		tx, err := m.startTransaction("release-upgrade", namesFromPackages(plan.Packages), snapshotID)
		if err != nil {
			return err
		}
		rb := &transactionRollback{}
		staged, err := m.prepare(plan.Packages)
		if err != nil {
			return m.finishFailed(tx, err)
		}
		defer func() {
			if cleanupErr := cleanupStaged(staged); cleanupErr != nil {
				fmt.Fprintf(os.Stderr, "yspm: staging cleanup failed: %v\n", cleanupErr)
			}
		}()
		if err := m.validateConflicts(staged, db); err != nil {
			return m.finishFailed(tx, err)
		}
		for _, sp := range staged {
			old := db.Packages[sp.Pkg.Name]
			installed, applyErr := m.applyStagedPackage(sp, db, rb, old.Explicit)
			if applyErr != nil {
				return m.finishFailedWithRollback(tx, rb, applyErr)
			}
			db.Packages[sp.Pkg.Name] = installed
		}
		db.Release, db.ABI = idx.Release, idx.ABI
		if err := store.SaveDBFor(m.User, db); err != nil {
			return m.finishFailedWithRollback(tx, rb, err)
		}
		// The release is committed. Keep this Manager on the new repository;
		// future Manager instances derive the same URL from the database release.
		restoreRepository = false
		cleanupErr := rb.finalize()
		statusErr := m.finishSuccess(tx)
		cacheErr := repo.CacheFetchedIndexFor(rawIndex, signature, m.User)
		if cacheErr != nil {
			cacheErr = fmt.Errorf("release upgraded but target index could not be cached: %w", cacheErr)
		}
		return errors.Join(cleanupErr, statusErr, cacheErr)
	})
}

func (m *Manager) Audit()error{
	db,err:=store.LoadDBFor(m.User);if err!=nil{return err};idx,err:=m.index();if err!=nil{return err}
	found:=0
	for name,p:=range db.Packages{var meta *model.Package;for i:=range idx.Packages{if idx.Packages[i].Name==name{meta=&idx.Packages[i];break}};if meta==nil{continue};for _,v:=range meta.Vulnerabilities{if v.FixedVersion!=""&&compareVersion(p.Version,v.FixedVersion)>=0{continue};fmt.Printf("%s %s: %s %s",name,p.Version,v.ID,valueOr(v.Severity,"unknown"));if v.FixedVersion!=""{fmt.Printf(" fixed in %s",v.FixedVersion)};if v.URL!=""{fmt.Printf(" %s",v.URL)};fmt.Println();found++}}
	if found==0{fmt.Println("No known vulnerabilities in installed package metadata.")};return nil
}

func (m *Manager) Build(root,output,name,version,desc,abi,arch,license,maintainer string,deps []model.Dependency,scripts string)(model.Package,error){
	p:=model.Package{Name:name,Version:version,Description:desc,ABI:abi,Architecture:arch,License:license,Maintainer:maintainer,Dependencies:deps,Format:"yspkg",Kind:"system",OS:"linux",Revision:1}
	if p.ABI==""{p.ABI=config.DefaultSystemABI};if p.Architecture==""{p.Architecture=m.arch};if p.License==""{p.License="unknown"}
	if err:=repo.BuildPackage(root,output,p,scripts);err!=nil{return model.Package{},err}
	meta,err:=repo.ReadPackageMetadata(output);if err!=nil{return model.Package{},err};return meta,nil
}

func (m *Manager) RepoIndex(dir,output,baseURL,release,abi string)error{_,err:=repo.BuildRepository(dir,output,baseURL,release,abi);return err}
func (m *Manager) RepoSign(index,key,sig string)error{return repo.SignRepositoryIndex(index,key,sig)}
func (m *Manager) GenerateKey(pub,priv string)error{return repo.GenerateKeypair(pub,priv)}

func (m *Manager) startTransaction(action string, packages []string, snapshot string) (model.Transaction, error) {
	tx := model.Transaction{ID: newID(), StartedAt: time.Now(), Action: action, Packages: packages, Status: "running", SnapshotBefore: snapshot}
	if err := store.AddTransactionFor(m.User, tx); err != nil {
		return model.Transaction{}, fmt.Errorf("record transaction start: %w", err)
	}
	return tx, nil
}

func (m *Manager) finishSuccess(tx model.Transaction) error {
	tx.Status = "success"
	tx.FinishedAt = time.Now()
	if err := store.UpdateTransactionFor(m.User, tx); err != nil {
		return fmt.Errorf("transaction committed but failed to record success: %w", err)
	}
	return nil
}

func (m *Manager) finishFailed(tx model.Transaction, cause error) error {
	tx.Status = "failed"
	tx.Error = cause.Error()
	tx.FinishedAt = time.Now()
	if err := store.UpdateTransactionFor(m.User, tx); err != nil {
		return errors.Join(cause, fmt.Errorf("also failed to record transaction failure: %w", err))
	}
	return cause
}

func (m *Manager) finishFailedWithRollback(tx model.Transaction, rb *transactionRollback, cause error) error {
	if err := rb.rollback(); err != nil {
		cause = errors.Join(cause, fmt.Errorf("rollback failed: %w", err))
	}
	return m.finishFailed(tx, cause)
}

func (m *Manager) finishCommitted(tx model.Transaction, cleanupErr error) error {
	statusErr := m.finishSuccess(tx)
	if cleanupErr != nil {
		return errors.Join(fmt.Errorf("transaction committed but rollback backup cleanup failed: %w", cleanupErr), statusErr)
	}
	return statusErr
}

func (m *Manager) RunBackground(action string, args []string, yes, autoSnapshot bool) error {
	if !m.User {
		if err := m.requirePrivileges("background " + action); err != nil {
			return err
		}
	}
	if !yes && !confirm("Start background " + action + " transaction? [y/N] ") {
		fmt.Println("Aborted.")
		return nil
	}
	tx, err := m.startTransaction(action, args, "")
	if err != nil {
		return err
	}
	logDir := m.Paths.Transactions
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return m.finishFailed(tx, fmt.Errorf("create transaction log directory: %w", err))
	}
	logFile, err := os.OpenFile(filepath.Join(logDir, tx.ID+".log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return m.finishFailed(tx, fmt.Errorf("open transaction log: %w", err))
	}
	cmd := exec.Command(os.Args[0], backgroundWorkerArgs(action, tx.ID, args, autoSnapshot)...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Env = append(os.Environ(), "YSPM_USER="+boolText(m.User), "YSPM_ARCH="+m.arch)
	if err := cmd.Start(); err != nil {
		closeErr := logFile.Close()
		startErr := fmt.Errorf("start background worker: %w", err)
		if closeErr != nil {
			startErr = errors.Join(startErr, fmt.Errorf("close transaction log: %w", closeErr))
		}
		return m.finishFailed(tx, startErr)
	}
	if err := logFile.Close(); err != nil {
		return fmt.Errorf("background worker started, but transaction log close failed: %w", err)
	}
	fmt.Printf("Transaction %s started in background.\n", tx.ID)
	return nil
}

func backgroundWorkerArgs(action, id string, args []string, autoSnapshot bool) []string {
	out := []string{"__worker", action, id}
	if autoSnapshot {
		out = append(out, "--snapshot")
	}
	out = append(out, "--")
	out = append(out, args...)
	return out
}

func (m *Manager) Worker(action, id string, args []string, yes, autoSnapshot bool) error {
	var operationErr error
	switch action {
	case "install":
		local := false
		for _, a := range args {
			if isLocalArchivePath(a) {
				local = true
				break
			}
		}
		if local {
			operationErr = m.InstallLocal(args, true, autoSnapshot)
		} else {
			operationErr = m.InstallMany(args, true, autoSnapshot)
		}
	case "remove":
		operationErr = m.RemoveMany(args, true, autoSnapshot)
	case "upgrade":
		operationErr = m.Upgrade(true, autoSnapshot)
	case "autoremove":
		operationErr = m.Autoremove(true, autoSnapshot)
	default:
		operationErr = fmt.Errorf("unsupported background action %q", action)
	}
	tx, err := store.GetTransactionFor(m.User, id)
	if err != nil {
		return errors.Join(operationErr, fmt.Errorf("load background transaction record: %w", err))
	}
	if operationErr == nil {
		tx.Status = "success"
	} else {
		tx.Status = "failed"
		tx.Error = operationErr.Error()
	}
	tx.FinishedAt = time.Now()
	if err := store.UpdateTransactionFor(m.User, tx); err != nil {
		return errors.Join(operationErr, fmt.Errorf("update background transaction record: %w", err))
	}
	return operationErr
}

func isLocalArchivePath(path string) bool {
	x := strings.ToLower(strings.TrimSpace(path))
	for _, suffix := range []string{".yspkg", ".tar", ".tar.gz", ".tgz", ".tar.xz", ".tar.zst", ".tar.bz2", ".zip"} {
		if strings.HasSuffix(x, suffix) {
			return true
		}
	}
	return false
}

func packageFilename(p model.Package)string{
	if p.Format=="yspkg"{return p.Name+"-"+p.Version+"-"+p.Architecture+".yspkg"}
	if p.Format==repo.HardcorePackageFormat{
		if u,err:=url.Parse(p.URL);err==nil&&u.Path!=""{name:=filepath.Base(u.Path);if name!="."&&name!="/"{return name}}
		return p.Name+".tar"
	}
	if p.Kind=="appimage"||p.Format=="appimage"{return p.Name+"-"+p.Version+".AppImage"}
	if p.Format==""{return p.Name+"-"+p.Version}
	return p.Name+"-"+p.Version+"."+strings.ReplaceAll(p.Format,"/","-")
}
func namesFromPackages(ps []model.Package)[]string{out:=make([]string,len(ps));for i,p:=range ps{out[i]=p.Name};return out}
func cleanupStaged(xs []stagedPackage) error {
	var cleanupErr error
	for _, x := range xs {
		path := x.CleanupStage
		if path == "" {
			path = x.Stage
		}
		if path == "" {
			continue
		}
		if err := os.RemoveAll(path); err != nil {
			cleanupErr = errors.Join(cleanupErr, fmt.Errorf("remove staging directory %s: %w", path, err))
		}
	}
	return cleanupErr
}
func dependsOn(ds []model.Dependency,name string)bool{for _,d:=range ds{if parseDependency(string(d)).Name==name{return true}};return false}
func containsName(xs []string,want string)bool{for _,x:=range xs{if x==want{return true}};return false}
func containsString(xs []string,want string)bool{return containsName(xs,want)}
func confirm(prompt string) bool {
	if prompt != "" { fmt.Print(prompt) }
	var answer string
	if _, err := fmt.Scanln(&answer); err != nil { return false }
	return strings.EqualFold(strings.TrimSpace(answer), "y")
}
func printInstallPlan(plan resolvedPlan,db model.Database){fmt.Printf("Transaction plan (%d package(s)):\n",len(plan.Packages));for _,p:=range plan.Packages{if old,ok:=db.Packages[p.Name];ok{fmt.Printf("  upgrade %-20s %s -> %s\n",p.Name,old.Version,p.Version)}else{fmt.Printf("  install %-20s %s\n",p.Name,p.Version)}}}
func valueOr(a,b string)string{if a==""{return b};return a}
func firstNonEmpty(a,b string)string{if a!=""{return a};return b}
func boolText(v bool)string{if v{return"1"};return"0"}
func newID()string{return fmt.Sprintf("%x",time.Now().UnixNano())}

func escapeDesktopText(s string) string { s=strings.ReplaceAll(s,"\\","\\\\"); return strings.ReplaceAll(strings.ReplaceAll(s,"\n"," "),";","\\;") }

func ownerForPath(db model.Database,path string)(string,bool){
	for name,p:=range db.Packages{
		for _,f:=range p.Files{if f==path{return name,true}}
		for _,e:=range p.Manifest{if e.Path==path{return name,true}}
	}
	return "",false
}
